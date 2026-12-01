package api

import (
	"fmt"
	"math"
	"net/http"
	"path/filepath"
	"sync"
	"time"

	"polycarbonate/internal/analyze"
	"polycarbonate/internal/store"
)

// One analysis job per release; three decoder workers inside a job.
type jobState struct {
	Running bool   `json:"running"`
	Done    int    `json:"done"`
	Total   int    `json:"total"`
	Err     string `json:"error,omitempty"`
}

var (
	jobMu sync.Mutex
	jobs  = map[int64]*jobState{}
)

// Library-wide batch analysis: one at a time, resumable by design since
// results are cached per path+size.
type batchState struct {
	Running      bool   `json:"running"`
	TracksDone   int    `json:"tracksDone"`
	TracksTotal  int    `json:"tracksTotal"`
	Skipped      int    `json:"skipped"`
	CurrentAlbum string `json:"currentAlbum,omitempty"`
	Err          string `json:"error,omitempty"`
	startedAt    time.Time
	stop         bool
}

var batch batchState

// analyzeTrack measures and fingerprints one file, skipping work already
// cached for the current file size. Returns whether it was skipped entirely.
func (s *Server) analyzeTrack(path string, size int64, force bool) (bool, error) {
	existing, _ := s.st.AnalysisFor(path)
	fresh := existing != nil && existing.Size == size
	if !force && fresh && existing.Fingerprint != "" {
		return true, nil
	}
	var rec *store.Analysis
	if fresh && !force {
		rec = existing // metrics current; only the fingerprint is missing
	} else {
		res, err := analyze.File(path)
		if err != nil {
			return false, err
		}
		rec = toStoreAnalysis(path, size, res)
		if existing != nil {
			rec.Fingerprint = existing.Fingerprint
		}
	}
	if rec.Fingerprint == "" || force {
		if fp, err := analyze.Fingerprint(path); err == nil {
			rec.Fingerprint = fp
		} // fingerprint failure is non-fatal; measurements still save
	}
	rec.AnalyzedAt = time.Now().Unix()
	return false, s.st.SaveAnalysis(rec)
}

func (s *Server) startAnalyzeAll(w http.ResponseWriter, r *http.Request) {
	jobMu.Lock()
	if batch.Running {
		jobMu.Unlock()
		writeJSON(w, map[string]bool{"started": false})
		return
	}
	batch = batchState{Running: true, startedAt: time.Now()}
	jobMu.Unlock()
	go s.runBatch()
	writeJSON(w, map[string]bool{"started": true})
}

func (s *Server) stopAnalyzeAll(w http.ResponseWriter, r *http.Request) {
	jobMu.Lock()
	batch.stop = true
	jobMu.Unlock()
	writeJSON(w, map[string]bool{"stopping": true})
}

func (s *Server) analyzeAllStatus(w http.ResponseWriter, r *http.Request) {
	jobMu.Lock()
	st := batch
	var etaSec float64
	if st.Running && st.TracksDone > st.Skipped+5 {
		rate := float64(st.TracksDone) / time.Since(st.startedAt).Seconds()
		if rate > 0 {
			etaSec = float64(st.TracksTotal-st.TracksDone) / rate
		}
	}
	jobMu.Unlock()
	writeJSON(w, map[string]any{
		"running": st.Running, "tracksDone": st.TracksDone, "tracksTotal": st.TracksTotal,
		"skipped": st.Skipped, "currentAlbum": st.CurrentAlbum, "error": st.Err,
		"etaSec": int(etaSec),
	})
}

func (s *Server) runBatch() {
	type task struct {
		path  string
		size  int64
		album string
	}
	defer func() {
		jobMu.Lock()
		batch.Running = false
		batch.CurrentAlbum = ""
		jobMu.Unlock()
	}()

	rels, err := s.st.ListReleases()
	if err != nil {
		jobMu.Lock()
		batch.Err = err.Error()
		jobMu.Unlock()
		return
	}
	var tasks []task
	for _, rel := range rels {
		full, err := s.st.GetRelease(rel.ID)
		if err != nil {
			continue
		}
		for _, t := range full.Tracks {
			tasks = append(tasks, task{path: t.Path, size: t.Size, album: rel.Album})
		}
	}
	jobMu.Lock()
	batch.TracksTotal = len(tasks)
	jobMu.Unlock()

	work := make(chan task)
	var wg sync.WaitGroup
	for i := 0; i < 3; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for t := range work {
				jobMu.Lock()
				stopped := batch.stop
				batch.CurrentAlbum = t.album
				jobMu.Unlock()
				if stopped {
					continue // drain
				}
				skipped, err := s.analyzeTrack(t.path, t.size, false)
				jobMu.Lock()
				batch.TracksDone++
				if skipped {
					batch.Skipped++
				}
				if err != nil {
					batch.Err = fmt.Sprintf("%s: %v", filepath.Base(t.path), err)
				}
				jobMu.Unlock()
			}
		}()
	}
	for _, t := range tasks {
		work <- t
	}
	close(work)
	wg.Wait()
}

func optF(v float64) *float64 {
	if math.IsNaN(v) || math.IsInf(v, 0) {
		return nil
	}
	return &v
}

func toStoreAnalysis(path string, size int64, r *analyze.Result) *store.Analysis {
	return &store.Analysis{
		Path: path, Size: size, AnalyzedAt: time.Now().Unix(),
		DR: optF(r.DR), LUFS: optF(r.LUFS), SamplePeakDb: optF(r.SamplePeakDb),
		TruePeakDb: optF(r.TruePeakDb), RmsDb: optF(r.RmsDb), CrestDb: optF(r.CrestDb),
		DcOffset: optF(r.DcOffset), ClipRuns: r.ClipRuns, Corr: optF(r.Corr),
		CorrHF: optF(r.CorrHF), AzimuthUs: optF(r.AzimuthUs), AzimuthConf: optF(r.AzimuthConf),
		CutoffHz: optF(r.CutoffHz), CutoffSlope: optF(r.CutoffSlope),
		UltraDb: optF(r.UltraDb), NoiseFloorDb: optF(r.NoiseFloorDb),
		SampleRate: r.SampleRate, Channels: r.Channels,
	}
}

func (s *Server) startAnalyze(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(r)
	if !ok {
		httpErr(w, 400, fmt.Errorf("bad id"))
		return
	}
	rel, err := s.st.GetRelease(id)
	if err != nil {
		httpErr(w, 404, fmt.Errorf("not found"))
		return
	}
	force := r.URL.Query().Get("force") == "1"

	jobMu.Lock()
	if st, ok := jobs[id]; ok && st.Running {
		jobMu.Unlock()
		writeJSON(w, map[string]bool{"started": false})
		return
	}
	st := &jobState{Running: true, Total: len(rel.Tracks)}
	jobs[id] = st
	jobMu.Unlock()

	tracks := rel.Tracks
	go func() {
		type task struct {
			path string
			size int64
		}
		work := make(chan task)
		var wg sync.WaitGroup
		for i := 0; i < 3; i++ {
			wg.Add(1)
			go func() {
				defer wg.Done()
				for t := range work {
					_, err := s.analyzeTrack(t.path, t.size, force)
					jobMu.Lock()
					st.Done++
					if err != nil {
						st.Err = fmt.Sprintf("%s: %v", filepath.Base(t.path), err)
					}
					jobMu.Unlock()
				}
			}()
		}
		for _, t := range tracks {
			work <- task{path: t.Path, size: t.Size}
		}
		close(work)
		wg.Wait()
		jobMu.Lock()
		st.Running = false
		jobMu.Unlock()
	}()
	writeJSON(w, map[string]bool{"started": true})
}

type trackAnalysis struct {
	ID       int64           `json:"id"`
	TrackNo  int             `json:"trackNo"`
	Disc     int             `json:"disc"`
	Title    string          `json:"title"`
	Analysis *store.Analysis `json:"analysis"`
}

func (s *Server) getAnalysis(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(r)
	if !ok {
		httpErr(w, 400, fmt.Errorf("bad id"))
		return
	}
	rel, err := s.st.GetRelease(id)
	if err != nil {
		httpErr(w, 404, fmt.Errorf("not found"))
		return
	}
	out := make([]trackAnalysis, 0, len(rel.Tracks))
	var drs, lufs, cutoffs []float64
	var tpMax = math.Inf(-1)
	var azWorst float64
	azSet := false
	var clips int64
	analyzed := 0
	for _, t := range rel.Tracks {
		a, _ := s.st.AnalysisFor(t.Path)
		if a != nil && a.Size != t.Size {
			a = nil // stale: file changed since analysis
		}
		out = append(out, trackAnalysis{ID: t.ID, TrackNo: t.TrackNo, Disc: t.Disc, Title: t.Title, Analysis: a})
		if a == nil {
			continue
		}
		analyzed++
		if a.DR != nil {
			drs = append(drs, *a.DR)
		}
		if a.LUFS != nil {
			lufs = append(lufs, *a.LUFS)
		}
		if a.CutoffHz != nil {
			cutoffs = append(cutoffs, *a.CutoffHz)
		}
		if a.TruePeakDb != nil && *a.TruePeakDb > tpMax {
			tpMax = *a.TruePeakDb
		}
		if a.AzimuthUs != nil && a.AzimuthConf != nil && *a.AzimuthConf >= 0.6 {
			if !azSet || math.Abs(*a.AzimuthUs) > math.Abs(azWorst) {
				azWorst = *a.AzimuthUs
				azSet = true
			}
		}
		clips += a.ClipRuns
	}
	mean := func(v []float64) *float64 {
		if len(v) == 0 {
			return nil
		}
		s := 0.0
		for _, x := range v {
			s += x
		}
		m := s / float64(len(v))
		return &m
	}
	minOf := func(v []float64) *float64 {
		if len(v) == 0 {
			return nil
		}
		m := v[0]
		for _, x := range v {
			if x < m {
				m = x
			}
		}
		return &m
	}
	album := map[string]any{
		"dr": mean(drs), "lufs": mean(lufs), "cutoffMin": minOf(cutoffs),
		"clipRuns": clips, "analyzed": analyzed, "total": len(rel.Tracks),
	}
	if !math.IsInf(tpMax, -1) {
		album["truePeakDb"] = tpMax
	}
	if azSet {
		album["azimuthUs"] = azWorst
	}
	jobMu.Lock()
	st := jobs[id]
	var stCopy *jobState
	if st != nil {
		c := *st
		stCopy = &c
	}
	jobMu.Unlock()
	writeJSON(w, map[string]any{
		"release": rel.Release, "tracks": out, "album": album, "job": stCopy,
	})
}
