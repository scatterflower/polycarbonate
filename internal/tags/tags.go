// Package tags reads and writes the tags inside audio files.
//
// Files are the source of truth for metadata; the database only indexes them.
// The rest of the program speaks one vocabulary whatever the file: an ordered
// list of KEY=value pairs with Vorbis-comment names, where a key may repeat.
// That is exactly what FLAC, Ogg Vorbis and Opus store. For the rest it is
// translated to and from ID3 (see id3.go) or MP4's tag atoms (see mp4.go).
//
//	FLAC            Vorbis comments, through metaflac
//	MP3             ID3v2.4
//	Ogg Vorbis/Opus Vorbis comments in the stream's header
//	WAV, AIFF       an ID3 chunk, with the format's own text fields kept in step
//	M4A (ALAC, AAC) the iTunes tag atoms
//	DSF             an ID3 tag after the audio
//	DSDIFF (.dff)   an ID3 chunk, with the title and artist chunks kept in step
//
// Every write goes to a new file beside the old one, which it replaces only
// once complete, and never alters the audio itself.
package tags

import (
	"bytes"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
)

// Vorbis comment keys: printable ASCII 0x20-0x7D excluding '='.
var keyRe = regexp.MustCompile(`^[\x20-\x3C\x3E-\x7D]+$`)

func ValidKey(k string) bool { return k != "" && keyRe.MatchString(k) }

// format is one kind of file that is written by this package itself.
type format interface {
	read(path string) ([][2]string, error)
	write(path string, pairs [][2]string) error // replaces every tag
	picture(path string, img []byte, mime string) error
}

func formatOf(path string) format {
	switch strings.ToLower(filepath.Ext(path)) {
	case ".mp3":
		return mp3Format{}
	case ".ogg", ".oga", ".opus":
		return oggFormat{}
	case ".wav", ".wave", ".aif", ".aiff", ".aifc":
		return riffFormat{}
	case ".m4a", ".m4b", ".mp4":
		return mp4Format{}
	case ".dsf":
		return dsfFormat{}
	case ".dff":
		return dffFormat{}
	}
	return nil
}

func isFLAC(path string) bool { return strings.EqualFold(filepath.Ext(path), ".flac") }

// Supported reports whether tags can be written to this kind of file.
func Supported(path string) bool { return isFLAC(path) || formatOf(path) != nil }

// Read returns a file's tags as ordered pairs, keys upper-cased, multiple
// values under one key as separate pairs.
func Read(path string) ([][2]string, error) {
	if isFLAC(path) {
		return readFLAC(path)
	}
	if f := formatOf(path); f != nil {
		return f.read(path)
	}
	return nil, fmt.Errorf("tags in %s files can't be read here", filepath.Ext(path))
}

// Overlay puts a file's tags, as this package reads them, over a tag map made
// by ffprobe (lower-cased keys, several values joined with "; "). It does so
// only for the ID3 and MP4 formats, where ffprobe reports just the first of
// several values and uses its own names for some tags; for the rest ffprobe's
// reading is already complete.
func Overlay(path string, m map[string]string) {
	switch formatOf(path).(type) {
	case mp3Format, riffFormat, mp4Format, dsfFormat, dffFormat:
	default:
		return
	}
	pairs, err := Read(path)
	if err != nil {
		return
	}
	first := map[string]bool{}
	for _, p := range pairs {
		k := strings.ToLower(p[0])
		if !first[k] {
			first[k] = true
			m[k] = p[1]
		} else {
			m[k] += "; " + p[1]
		}
	}
}

// Edit replaces the given keys on one file: every key in set or remove is
// cleared, then each set value is written (multiple values allowed).
func Edit(path string, set map[string][]string, remove []string) error {
	if isFLAC(path) {
		return editFLAC(path, set, remove)
	}
	f := formatOf(path)
	if f == nil {
		return fmt.Errorf("tags can't be written to %s files", filepath.Ext(path))
	}
	gone := map[string]bool{}
	for k := range set {
		k = strings.ToUpper(strings.TrimSpace(k))
		if !ValidKey(k) {
			return fmt.Errorf("invalid tag key %q", k)
		}
		gone[k] = true
	}
	for _, k := range remove {
		gone[strings.ToUpper(strings.TrimSpace(k))] = true
	}
	if len(gone) == 0 {
		return nil
	}
	cur, err := f.read(path)
	if err != nil {
		return err
	}
	var next [][2]string
	for _, p := range cur {
		if !gone[p[0]] {
			next = append(next, p)
		}
	}
	// (in a steady order, so that the same edit always writes the same file)
	keys := make([]string, 0, len(set))
	for k := range set {
		keys = append(keys, k)
	}
	sortStrings(keys)
	for _, k := range keys {
		for _, v := range set[k] {
			if strings.TrimSpace(v) != "" {
				next = append(next, [2]string{strings.ToUpper(strings.TrimSpace(k)), v})
			}
		}
	}
	return f.write(path, next)
}

func sortStrings(s []string) {
	for i := 1; i < len(s); i++ {
		for j := i; j > 0 && s[j] < s[j-1]; j-- {
			s[j], s[j-1] = s[j-1], s[j]
		}
	}
}

// SetAll replaces a file's tags with exactly the given ordered pairs. It is
// how a journalled earlier state is restored.
func SetAll(path string, pairs [][2]string) error {
	if isFLAC(path) {
		return setAllFLAC(path, pairs)
	}
	f := formatOf(path)
	if f == nil {
		return fmt.Errorf("tags can't be written to %s files", filepath.Ext(path))
	}
	for _, p := range pairs {
		if !ValidKey(strings.ToUpper(strings.TrimSpace(p[0]))) {
			return fmt.Errorf("invalid tag key %q", p[0])
		}
	}
	return f.write(path, pairs)
}

// EmbedPicture replaces the pictures in a file with one front cover.
func EmbedPicture(path, imgPath string) error {
	if isFLAC(path) {
		return embedPictureFLAC(path, imgPath)
	}
	f := formatOf(path)
	if f == nil {
		return fmt.Errorf("pictures can't be written to %s files", filepath.Ext(path))
	}
	img, err := os.ReadFile(imgPath)
	if err != nil {
		return err
	}
	mime := "image/jpeg"
	switch {
	case bytes.HasPrefix(img, []byte("\x89PNG")):
		mime = "image/png"
	case bytes.HasPrefix(img, []byte("GIF8")):
		mime = "image/gif"
	case bytes.HasPrefix(img, []byte("RIFF")) && len(img) > 12 && string(img[8:12]) == "WEBP":
		mime = "image/webp"
	}
	return f.picture(path, img, mime)
}

// replaceFile writes a new version of path with fill and puts it in the old
// one's place: same permissions, same modification time (as metaflac is told
// to keep it for FLAC), and nothing changed at all if fill fails.
func replaceFile(path string, fill func(src *os.File, dst io.Writer) error) (err error) {
	src, err := os.Open(path)
	if err != nil {
		return err
	}
	defer src.Close()
	st, err := src.Stat()
	if err != nil {
		return err
	}
	tmp, err := os.CreateTemp(filepath.Dir(path), ".tags-*"+filepath.Ext(path))
	if err != nil {
		return err
	}
	defer func() {
		if err != nil {
			tmp.Close()
			os.Remove(tmp.Name())
		}
	}()
	w := newBufWriter(tmp)
	if err = fill(src, w); err != nil {
		return err
	}
	if err = w.Flush(); err != nil {
		return err
	}
	if err = tmp.Chmod(st.Mode().Perm()); err != nil {
		return err
	}
	if err = tmp.Sync(); err != nil {
		return err
	}
	if err = tmp.Close(); err != nil {
		return err
	}
	if err = os.Chtimes(tmp.Name(), st.ModTime(), st.ModTime()); err != nil {
		return err
	}
	return os.Rename(tmp.Name(), path)
}

// --- FLAC, through metaflac ---

func readFLAC(path string) ([][2]string, error) {
	out, err := exec.Command("metaflac", "--no-utf8-convert", "--export-tags-to=-", path).Output()
	if err != nil {
		return nil, err
	}
	var tags [][2]string
	for _, line := range strings.Split(string(out), "\n") {
		line = strings.TrimRight(line, "\r")
		if line == "" {
			continue
		}
		k, v, ok := strings.Cut(line, "=")
		if !ok {
			// Continuation of a multi-line value: append to previous.
			if n := len(tags); n > 0 {
				tags[n-1][1] += "\n" + line
			}
			continue
		}
		tags = append(tags, [2]string{strings.ToUpper(k), v})
	}
	return tags, nil
}

func editFLAC(path string, set map[string][]string, remove []string) error {
	args := []string{"--preserve-modtime", "--no-utf8-convert"}
	seen := map[string]bool{}
	clear := func(k string) {
		k = strings.ToUpper(strings.TrimSpace(k))
		if k != "" && !seen[k] {
			seen[k] = true
			args = append(args, "--remove-tag="+k)
		}
	}
	for k := range set {
		clear(k)
	}
	for _, k := range remove {
		clear(k)
	}
	for k, vals := range set {
		k = strings.ToUpper(strings.TrimSpace(k))
		if !ValidKey(k) {
			return fmt.Errorf("invalid tag key %q", k)
		}
		for _, v := range vals {
			if strings.TrimSpace(v) == "" {
				continue
			}
			args = append(args, "--set-tag="+k+"="+v)
		}
	}
	if len(args) == 2 {
		return nil
	}
	args = append(args, path)
	if out, err := exec.Command("metaflac", args...).CombinedOutput(); err != nil {
		return fmt.Errorf("metaflac %s: %v: %s", path, err, strings.TrimSpace(string(out)))
	}
	return nil
}

func setAllFLAC(path string, pairs [][2]string) error {
	args := []string{"--preserve-modtime", "--no-utf8-convert", "--remove-all-tags"}
	for _, p := range pairs {
		k := strings.ToUpper(strings.TrimSpace(p[0]))
		if !ValidKey(k) {
			return fmt.Errorf("invalid tag key %q", k)
		}
		args = append(args, "--set-tag="+k+"="+p[1])
	}
	args = append(args, path)
	if out, err := exec.Command("metaflac", args...).CombinedOutput(); err != nil {
		return fmt.Errorf("metaflac %s: %v: %s", path, err, strings.TrimSpace(string(out)))
	}
	return nil
}

func embedPictureFLAC(path, imgPath string) error {
	if out, err := exec.Command("metaflac", "--preserve-modtime",
		"--remove", "--block-type=PICTURE", "--dont-use-padding", path).CombinedOutput(); err != nil {
		return fmt.Errorf("metaflac remove picture: %v: %s", err, strings.TrimSpace(string(out)))
	}
	if out, err := exec.Command("metaflac", "--preserve-modtime",
		"--import-picture-from="+imgPath, path).CombinedOutput(); err != nil {
		return fmt.Errorf("metaflac import picture: %v: %s", err, strings.TrimSpace(string(out)))
	}
	return nil
}
