package api

import (
	"crypto/sha1"
	"encoding/hex"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"sync"
)

// Downscaled cover art. The original file is never touched; resized JPEG
// copies are generated on first request and kept in the thumb cache
// (<data>/thumbs), keyed by source path + mtime + size so replaced art gets
// fresh thumbs automatically.

// thumbSizes are the only widths ever generated (shorter side, px). Requests
// snap up to the next bucket, so the cache stays bounded per cover.
var thumbSizes = []int{96, 192, 384, 768, 1200}

// snapThumb returns the smallest bucket >= n, or 0 when the original should
// be served (no/invalid size, or larger than the biggest bucket).
func snapThumb(n int) int {
	if n <= 0 {
		return 0
	}
	for _, s := range thumbSizes {
		if s >= n {
			return s
		}
	}
	return 0
}

// artVersion is a short token that changes whenever the art file does; clients
// put it in the URL so responses can be cached immutably.
func artVersion(path string) string {
	fi, err := os.Stat(path)
	if err != nil {
		return ""
	}
	return strconv.FormatInt(fi.ModTime().Unix()^(fi.Size()<<20), 36)
}

type thumber struct {
	dir  string
	sem  chan struct{} // bounds concurrent ffmpeg resizes
	mu   sync.Mutex
	busy map[string]*sync.WaitGroup // in-flight generations, by dest path
}

func newThumber(dir string) *thumber {
	return &thumber{dir: dir, sem: make(chan struct{}, 2), busy: map[string]*sync.WaitGroup{}}
}

// path returns the cached thumbnail for src at size, generating it if needed.
func (t *thumber) path(src string, size int) (string, error) {
	if t == nil || t.dir == "" {
		return "", fmt.Errorf("thumbs disabled")
	}
	fi, err := os.Stat(src)
	if err != nil {
		return "", err
	}
	h := sha1.Sum([]byte(fmt.Sprintf("%s\x00%d\x00%d", src, fi.ModTime().UnixNano(), fi.Size())))
	dst := filepath.Join(t.dir, fmt.Sprintf("%s-%d.jpg", hex.EncodeToString(h[:10]), size))
	if _, err := os.Stat(dst); err == nil {
		return dst, nil
	}

	// One generation per destination; concurrent requests wait for it.
	t.mu.Lock()
	if wg, ok := t.busy[dst]; ok {
		t.mu.Unlock()
		wg.Wait()
		if _, err := os.Stat(dst); err != nil {
			return "", err
		}
		return dst, nil
	}
	wg := &sync.WaitGroup{}
	wg.Add(1)
	t.busy[dst] = wg
	t.mu.Unlock()
	defer func() {
		t.mu.Lock()
		delete(t.busy, dst)
		t.mu.Unlock()
		wg.Done()
	}()

	t.sem <- struct{}{}
	defer func() { <-t.sem }()

	tmp, err := os.CreateTemp(t.dir, "tmp-*.jpg")
	if err != nil {
		return "", err
	}
	tmp.Close()
	defer os.Remove(tmp.Name())
	// Shorter side -> size, never upscaling; aspect preserved.
	vf := fmt.Sprintf("scale=w='if(lte(iw,ih),min(%d,iw),-2)':h='if(lte(iw,ih),-2,min(%d,ih))':flags=lanczos", size, size)
	out, err := exec.Command("ffmpeg", "-v", "error", "-y", "-i", src,
		"-frames:v", "1", "-vf", vf, "-pix_fmt", "yuvj420p", "-q:v", "3", "-f", "mjpeg", tmp.Name()).CombinedOutput()
	if err != nil {
		return "", fmt.Errorf("resize: %v: %s", err, out)
	}
	if fi, err := os.Stat(tmp.Name()); err != nil || fi.Size() == 0 {
		return "", fmt.Errorf("resize produced nothing")
	}
	if err := os.Rename(tmp.Name(), dst); err != nil {
		return "", err
	}
	return dst, nil
}
