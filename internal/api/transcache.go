package api

import (
	"crypto/sha1"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"sync"
	"time"
)

// transCache keeps converted streams (lossy profiles, DSD-to-PCM, resampled
// FLAC) as complete files so they can be served with byte ranges.
//
// A stream piped straight out of ffmpeg has no length and cannot be resumed:
// when a phone's connection drops mid-track the player just sees the data end.
// A file can be seeked, re-requested from an offset, and cached by the client.
// Encoding a whole track takes a few seconds; the next track in a queue is
// requested ahead of time, so in practice only the first one waits.
type transCache struct {
	dir  string
	mu   sync.Mutex
	busy map[string]*transJob
}

type transJob struct {
	done chan struct{}
	err  error
}

var errBusy = errors.New("no transcode slot free")

const (
	transCacheMax  = 6 << 30 // start evicting above this
	transCacheKeep = 4 << 30 // ...down to this
)

func newTransCache(dir string) *transCache {
	return &transCache{dir: dir, busy: map[string]*transJob{}}
}

// get returns the cached conversion of src for the given profile, producing it
// first if needed. acquire reserves an encoder slot (nil release / false when
// none is free).
func (c *transCache) get(src, key string, prof []string, acquire func() (func(), bool)) (string, error) {
	fi, err := os.Stat(src)
	if err != nil {
		return "", err
	}
	h := sha1.Sum([]byte(fmt.Sprintf("%s\x00%d\x00%d\x00%s", src, fi.ModTime().UnixNano(), fi.Size(), key)))
	dst := filepath.Join(c.dir, hex.EncodeToString(h[:12]))
	if _, err := os.Stat(dst); err == nil {
		now := time.Now()
		os.Chtimes(dst, now, now) // recently used
		return dst, nil
	}

	c.mu.Lock()
	if job, ok := c.busy[dst]; ok {
		c.mu.Unlock()
		<-job.done
		if job.err != nil {
			return "", job.err
		}
		return dst, nil
	}
	release, ok := acquire()
	if !ok {
		c.mu.Unlock()
		return "", errBusy
	}
	job := &transJob{done: make(chan struct{})}
	c.busy[dst] = job
	c.mu.Unlock()

	job.err = c.encode(src, dst, prof)
	release()
	c.mu.Lock()
	delete(c.busy, dst)
	c.mu.Unlock()
	close(job.done)
	if job.err != nil {
		return "", job.err
	}
	go c.evict()
	return dst, nil
}

// encode runs ffmpeg to completion regardless of whether the requesting
// client is still there: the result is useful to the retry that follows.
func (c *transCache) encode(src, dst string, prof []string) error {
	tmp, err := os.CreateTemp(c.dir, "tmp-*")
	if err != nil {
		return err
	}
	tmp.Close()
	defer os.Remove(tmp.Name())
	args := append([]string{"-v", "error", "-y", "-i", src, "-vn", "-map", "0:a:0"}, prof...)
	args = append(args, tmp.Name())
	if out, err := exec.Command("ffmpeg", args...).CombinedOutput(); err != nil {
		return fmt.Errorf("ffmpeg: %v: %s", err, out)
	}
	if fi, err := os.Stat(tmp.Name()); err != nil || fi.Size() == 0 {
		return fmt.Errorf("ffmpeg produced nothing")
	}
	return os.Rename(tmp.Name(), dst)
}

// evict removes the least recently used files once the cache is over its cap.
func (c *transCache) evict() {
	entries, err := os.ReadDir(c.dir)
	if err != nil {
		return
	}
	type item struct {
		path string
		size int64
		used time.Time
	}
	var items []item
	var total int64
	for _, e := range entries {
		fi, err := e.Info()
		if err != nil || fi.IsDir() {
			continue
		}
		items = append(items, item{filepath.Join(c.dir, e.Name()), fi.Size(), fi.ModTime()})
		total += fi.Size()
	}
	if total <= transCacheMax {
		return
	}
	sort.Slice(items, func(i, j int) bool { return items[i].used.Before(items[j].used) })
	for _, it := range items {
		if total <= transCacheKeep {
			break
		}
		if os.Remove(it.path) == nil {
			total -= it.size
		}
	}
}
