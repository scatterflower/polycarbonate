// Package journal is the append-only log of metadata writes. Every entry
// stores a file's complete tag state before and after an edit, so any write
// can be reverted later.
package journal

import (
	"bufio"
	"encoding/json"
	"fmt"
	"os"
	"strconv"
	"sync"
	"time"
)

type Entry struct {
	ID     string      `json:"id"`
	Ts     time.Time   `json:"ts"`
	Op     string      `json:"op"` // "tags", "revert", "picture"
	Path   string      `json:"path"`
	Before [][2]string `json:"before"`
	After  [][2]string `json:"after"`
}

type Journal struct {
	path string
	mu   sync.Mutex
}

func Open(path string) *Journal { return &Journal{path: path} }

func (j *Journal) Append(op, filePath string, before, after [][2]string) (*Entry, error) {
	j.mu.Lock()
	defer j.mu.Unlock()
	e := Entry{
		ID:     strconv.FormatInt(time.Now().UnixNano(), 36),
		Ts:     time.Now().UTC(),
		Op:     op,
		Path:   filePath,
		Before: before,
		After:  after,
	}
	f, err := os.OpenFile(j.path, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o644)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	b, err := json.Marshal(e)
	if err != nil {
		return nil, err
	}
	if _, err := f.Write(append(b, '\n')); err != nil {
		return nil, err
	}
	return &e, nil
}

// All returns every entry, oldest first. The journal is small (one line per
// file write); reading it whole keeps the format trivially recoverable.
func (j *Journal) All() ([]Entry, error) {
	j.mu.Lock()
	defer j.mu.Unlock()
	f, err := os.Open(j.path)
	if os.IsNotExist(err) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	defer f.Close()
	var out []Entry
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 1<<20), 1<<24)
	for sc.Scan() {
		var e Entry
		if json.Unmarshal(sc.Bytes(), &e) == nil {
			out = append(out, e)
		}
	}
	return out, sc.Err()
}

func (j *Journal) Get(id string) (*Entry, error) {
	all, err := j.All()
	if err != nil {
		return nil, err
	}
	for i := range all {
		if all[i].ID == id {
			return &all[i], nil
		}
	}
	return nil, fmt.Errorf("journal entry %s not found", id)
}

// Rename follows files that have moved: every entry about an old path is
// re-pointed at its new one, so a moved file keeps its history (and its undo).
func (j *Journal) Rename(paths map[string]string) error {
	if len(paths) == 0 {
		return nil
	}
	j.mu.Lock()
	defer j.mu.Unlock()
	f, err := os.Open(j.path)
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		return err
	}
	var lines [][]byte
	changed := false
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 1<<20), 1<<24)
	for sc.Scan() {
		line := append([]byte(nil), sc.Bytes()...)
		var e Entry
		if json.Unmarshal(line, &e) == nil {
			if to, ok := paths[e.Path]; ok {
				e.Path = to
				if b, err := json.Marshal(e); err == nil {
					line, changed = b, true
				}
			}
		}
		lines = append(lines, line)
	}
	f.Close()
	if err := sc.Err(); err != nil || !changed {
		return err
	}
	tmp := j.path + ".tmp"
	out, err := os.OpenFile(tmp, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o644)
	if err != nil {
		return err
	}
	w := bufio.NewWriter(out)
	for _, l := range lines {
		w.Write(l)
		w.WriteByte('\n')
	}
	if err := w.Flush(); err != nil {
		out.Close()
		os.Remove(tmp)
		return err
	}
	if err := out.Close(); err != nil {
		os.Remove(tmp)
		return err
	}
	return os.Rename(tmp, j.path)
}
