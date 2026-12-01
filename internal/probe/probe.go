// Package probe wraps ffprobe for technical info, and metaflac for exact
// (multi-value-preserving) Vorbis comment reads on FLAC files.
package probe

import (
	"encoding/json"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
)

type Result struct {
	Format struct {
		Duration string            `json:"duration"`
		Tags     map[string]string `json:"tags"`
	} `json:"format"`
	Streams []struct {
		CodecType        string            `json:"codec_type"`
		CodecName        string            `json:"codec_name"`
		SampleRate       string            `json:"sample_rate"`
		SampleFmt        string            `json:"sample_fmt"`
		Channels         int               `json:"channels"`
		BitsPerRawSample string            `json:"bits_per_raw_sample"`
		BitsPerSample    int               `json:"bits_per_sample"`
		Tags             map[string]string `json:"tags"`
	} `json:"streams"`
}

func Probe(path string) (*Result, error) {
	out, err := exec.Command("ffprobe", "-v", "quiet", "-print_format", "json",
		"-show_format", "-show_streams", path).Output()
	if err != nil {
		return nil, err
	}
	var r Result
	if err := json.Unmarshal(out, &r); err != nil {
		return nil, err
	}
	return &r, nil
}

// Tags merges format- and stream-level tags with lowercased keys.
func (p *Result) Tags() map[string]string {
	m := map[string]string{}
	add := func(src map[string]string) {
		for k, v := range src {
			m[strings.ToLower(k)] = v
		}
	}
	for _, st := range p.Streams {
		if st.CodecType == "audio" {
			add(st.Tags)
		}
	}
	add(p.Format.Tags)
	return m
}

func (p *Result) DurationMs() int64 {
	f, err := strconv.ParseFloat(p.Format.Duration, 64)
	if err != nil {
		return 0
	}
	return int64(f * 1000)
}

func (p *Result) AudioStream() (codec string, sampleRate, bits, channels int) {
	for _, st := range p.Streams {
		if st.CodecType != "audio" {
			continue
		}
		codec = st.CodecName
		sampleRate, _ = strconv.Atoi(st.SampleRate)
		channels = st.Channels
		bits, _ = strconv.Atoi(st.BitsPerRawSample)
		if bits == 0 {
			bits = st.BitsPerSample
		}
		return
	}
	return
}

// IsFLAC reports whether the file is FLAC by name. (Whether tags can be
// written to a file is tags.Supported, which covers more than FLAC.)
func IsFLAC(path string) bool {
	return strings.EqualFold(filepath.Ext(path), ".flac")
}
