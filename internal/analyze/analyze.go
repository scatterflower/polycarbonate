// Package analyze computes per-track audio measurements in one streaming
// pass over ffmpeg-decoded float PCM:
//
//   - TT DR ("Measuring DR ENv3") and EBU R128 integrated loudness: direct
//     port of saladbar's TrackAnalyzer (BS.1770-4 K-weighting + gating).
//   - True peak (4x oversampled), sample peak, RMS, crest, DC offset, clipping.
//   - Stereo correlation (full band + >8 kHz).
//   - Azimuth skew: coherence-weighted interchannel delay from averaged
//     cross-spectra, with sub-sample interpolation.
//   - Bandwidth/rolloff: cutoff frequency and slope vs the midband plateau,
//     plus ultrasonic level (lossy-transcode tell).
package analyze

import (
	"bufio"
	"encoding/binary"
	"fmt"
	"io"
	"math"
	"math/cmplx"
	"os/exec"
	"sort"

	"polycarbonate/internal/probe"
)

// Result holds every measurement; NaN means "not applicable/undetermined".
type Result struct {
	DR           float64
	LUFS         float64
	SamplePeakDb float64
	TruePeakDb   float64
	RmsDb        float64
	CrestDb      float64
	DcOffset     float64
	ClipRuns     int64
	Corr         float64
	CorrHF       float64
	AzimuthUs    float64
	AzimuthConf  float64
	CutoffHz     float64
	CutoffSlope  float64 // dB/octave at the knee
	UltraDb      float64 // mean level 16k..Nyquist relative to plateau
	NoiseFloorDb float64
	SampleRate   int
	Channels     int
}

const (
	winN    = 8192
	maxLagN = 64
)

type biquad struct{ b0, b1, b2, a1, a2, z1, z2 float64 }

func (q *biquad) step(x float64) float64 {
	y := q.b0*x + q.z1
	q.z1 = q.b1*x - q.a1*y + q.z2
	q.z2 = q.b2*x - q.a2*y
	return y
}

// K-weighting designed from the BS.1770 analog-prototype constants (same
// parameterization as libebur128/saladbar), valid for any sample rate.
func kWeight(rate float64) (shelf, highpass biquad) {
	{
		db := 3.999843853973347
		f0 := 1681.974450955533
		Q := 0.7071752369554196
		K := math.Tan(math.Pi * f0 / rate)
		Vh := math.Pow(10, db/20)
		Vb := math.Pow(Vh, 0.4996667741545416)
		a0 := 1 + K/Q + K*K
		shelf = biquad{
			b0: (Vh + Vb*K/Q + K*K) / a0,
			b1: 2 * (K*K - Vh) / a0,
			b2: (Vh - Vb*K/Q + K*K) / a0,
			a1: 2 * (K*K - 1) / a0,
			a2: (1 - K/Q + K*K) / a0,
		}
	}
	{
		f0 := 38.13547087602444
		Q := 0.5003270373238773
		K := math.Tan(math.Pi * f0 / rate)
		a0 := 1 + K/Q + K*K
		highpass = biquad{
			b0: 1, b1: -2, b2: 1,
			a1: 2 * (K*K - 1) / a0,
			a2: (1 - K/Q + K*K) / a0,
		}
	}
	return
}

// truePeak4x is a 4-phase polyphase windowed-sinc interpolator per channel.
type truePeak4x struct {
	taps  [4][]float64
	hist  []float64
	pos   int
	ntaps int
	peak  float64
}

func newTruePeak() *truePeak4x {
	const perPhase = 12
	tp := &truePeak4x{ntaps: perPhase}
	total := perPhase * 4
	center := float64(total-1) / 2
	for n := 0; n < total; n++ {
		x := (float64(n) - center) / 4
		var s float64
		if x == 0 {
			s = 1
		} else {
			s = math.Sin(math.Pi*x) / (math.Pi * x)
		}
		// Blackman window
		w := 0.42 - 0.5*math.Cos(2*math.Pi*float64(n)/float64(total-1)) +
			0.08*math.Cos(4*math.Pi*float64(n)/float64(total-1))
		tp.taps[n%4] = append(tp.taps[n%4], s*w)
	}
	tp.hist = make([]float64, perPhase)
	return tp
}

func (tp *truePeak4x) push(s float64) {
	tp.hist[tp.pos] = s
	tp.pos = (tp.pos + 1) % tp.ntaps
	for p := 0; p < 4; p++ {
		acc := 0.0
		taps := tp.taps[p]
		for k := 0; k < tp.ntaps; k++ {
			acc += taps[k] * tp.hist[(tp.pos-1-k+2*tp.ntaps)%tp.ntaps]
		}
		if a := math.Abs(acc); a > tp.peak {
			tp.peak = a
		}
	}
}

// Fingerprint computes the chromaprint acoustic fingerprint via fpcalc
// (first 120 s: standard for AcoustID-style matching).
func Fingerprint(path string) (string, error) {
	out, err := exec.Command("fpcalc", "-length", "120", path).Output()
	if err != nil {
		return "", fmt.Errorf("fpcalc: %w", err)
	}
	for _, line := range splitLines(string(out)) {
		if v, ok := cutPrefix(line, "FINGERPRINT="); ok {
			return v, nil
		}
	}
	return "", fmt.Errorf("fpcalc: no fingerprint in output")
}

func splitLines(s string) []string {
	var out []string
	start := 0
	for i := 0; i < len(s); i++ {
		if s[i] == '\n' {
			out = append(out, s[start:i])
			start = i + 1
		}
	}
	if start < len(s) {
		out = append(out, s[start:])
	}
	return out
}

func cutPrefix(s, prefix string) (string, bool) {
	if len(s) >= len(prefix) && s[:len(prefix)] == prefix {
		return s[len(prefix):], true
	}
	return "", false
}

// File decodes and analyzes one audio file.
func File(path string) (*Result, error) {
	pr, err := probe.Probe(path)
	if err != nil {
		return nil, fmt.Errorf("probe: %w", err)
	}
	_, rate, _, channels := pr.AudioStream()
	if rate <= 0 || channels <= 0 {
		return nil, fmt.Errorf("no audio stream")
	}
	if channels > 2 {
		channels = 2 // downmix-free: analyze first two channels
	}

	cmd := exec.Command("ffmpeg", "-v", "error", "-i", path,
		"-map", "0:a:0", "-ac", fmt.Sprint(channels), "-f", "f32le", "-acodec", "pcm_f32le", "-")
	out, err := cmd.StdoutPipe()
	if err != nil {
		return nil, err
	}
	if err := cmd.Start(); err != nil {
		return nil, err
	}
	defer cmd.Wait()

	a := newAnalyzer(rate, channels)
	rd := bufio.NewReaderSize(out, 1<<20)
	buf := make([]byte, 4*channels*4096)
	for {
		n, err := io.ReadFull(rd, buf)
		if n > 0 {
			frames := n / (4 * channels)
			a.process(buf[:frames*4*channels], frames)
		}
		if err != nil {
			break
		}
	}
	return a.finalize(), nil
}

type analyzer struct {
	rate, channels int

	// TT DR
	drBlockSize, drBlockFill int
	drSumSq                  []float64
	drBlockPeak              []float64
	drRms2, drPeaks          [][]float64

	// R128
	shelf, hp                  []biquad
	subBlockSize, subBlockFill int
	subBlockEnergy             float64
	subBlocks, gatingMeans     []float64

	// basics
	samplePeak float64
	sumSq      float64
	sumDC      float64
	nSamples   int64
	clipRuns   int64
	clipRun    int
	tp         []*truePeak4x
	sumLR      float64
	sumLL      float64
	sumRR      float64

	// spectral
	fft      *fft
	winBufL  []float64
	winBufR  []float64
	winFill  int
	hann     []float64
	nWin     int
	psd      []float64    // mono power spectrum accumulator
	sxx, syy []float64    // per-channel power
	sxy      []complex128 // cross-spectrum
	scratchL []complex128
	scratchR []complex128
	azBuf    []complex128
	azLags   []float64 // per-window interchannel lag (samples), HF band
}

func newAnalyzer(rate, channels int) *analyzer {
	a := &analyzer{rate: rate, channels: channels}
	a.drBlockSize = int(3*float64(rate) + 0.5)
	a.drSumSq = make([]float64, channels)
	a.drBlockPeak = make([]float64, channels)
	a.drRms2 = make([][]float64, channels)
	a.drPeaks = make([][]float64, channels)
	sh, hp := kWeight(float64(rate))
	for c := 0; c < channels; c++ {
		a.shelf = append(a.shelf, sh)
		a.hp = append(a.hp, hp)
		a.tp = append(a.tp, newTruePeak())
	}
	a.subBlockSize = rate / 10
	a.fft = newFFT(winN)
	a.winBufL = make([]float64, winN)
	a.winBufR = make([]float64, winN)
	a.hann = make([]float64, winN)
	for i := range a.hann {
		a.hann[i] = 0.5 - 0.5*math.Cos(2*math.Pi*float64(i)/float64(winN-1))
	}
	half := winN/2 + 1
	a.psd = make([]float64, half)
	a.sxx = make([]float64, half)
	a.syy = make([]float64, half)
	a.sxy = make([]complex128, half)
	a.scratchL = make([]complex128, winN)
	a.scratchR = make([]complex128, winN)
	a.azBuf = make([]complex128, winN)
	return a
}

func (a *analyzer) process(raw []byte, frames int) {
	ch := a.channels
	for f := 0; f < frames; f++ {
		var l, r float64
		for c := 0; c < ch; c++ {
			bits := binary.LittleEndian.Uint32(raw[(f*ch+c)*4:])
			s := float64(math.Float32frombits(bits))
			if math.IsNaN(s) {
				s = 0
			}
			as := math.Abs(s)
			if as > a.samplePeak {
				a.samplePeak = as
			}
			a.drSumSq[c] += s * s
			if as > a.drBlockPeak[c] {
				a.drBlockPeak[c] = as
			}
			z := a.hp[c].step(a.shelf[c].step(s))
			a.subBlockEnergy += z * z
			a.tp[c].push(s)
			a.sumSq += s * s
			a.sumDC += s
			a.nSamples++
			if as >= 0.999 {
				a.clipRun++
			} else {
				if a.clipRun >= 2 {
					a.clipRuns++
				}
				a.clipRun = 0
			}
			if c == 0 {
				l = s
			} else {
				r = s
			}
		}
		if ch == 1 {
			r = l
		}
		a.sumLR += l * r
		a.sumLL += l * l
		a.sumRR += r * r

		a.winBufL[a.winFill] = l
		a.winBufR[a.winFill] = r
		a.winFill++
		if a.winFill == winN {
			a.flushWindow()
			a.winFill = 0
		}

		a.drBlockFill++
		if a.drBlockFill == a.drBlockSize {
			a.finishDrBlock()
		}
		a.subBlockFill++
		if a.subBlockFill == a.subBlockSize {
			a.finishSubBlock()
		}
	}
}

func (a *analyzer) flushWindow() {
	for i := 0; i < winN; i++ {
		w := a.hann[i]
		a.scratchL[i] = complex(a.winBufL[i]*w, 0)
		a.scratchR[i] = complex(a.winBufR[i]*w, 0)
	}
	a.fft.transform(a.scratchL, false)
	a.fft.transform(a.scratchR, false)
	half := winN/2 + 1
	for i := 0; i < half; i++ {
		L, R := a.scratchL[i], a.scratchR[i]
		m := (L + R) * 0.5
		a.psd[i] += real(m)*real(m) + imag(m)*imag(m)
		a.sxx[i] += real(L)*real(L) + imag(L)*imag(L)
		a.syy[i] += real(R)*real(R) + imag(R)*imag(R)
		a.sxy[i] += L * cmplx.Conj(R)
	}
	a.nWin++
	if a.channels >= 2 {
		a.windowAzimuth()
	}
}

// windowAzimuth estimates this window's interchannel lag from the raw
// cross-correlation of the >5 kHz band: azimuth error scales with frequency,
// and restricting to HF rejects panned/reverberant content bias. The track
// value is the MEDIAN over windows (steady across content, matches the validated
// offline method).
func (a *analyzer) windowAzimuth() {
	nyq := float64(a.rate) / 2
	half := winN / 2
	bLo := int(5000 / nyq * float64(half))
	bHi := int(math.Min(20000, nyq*0.95) / nyq * float64(half))
	if bLo >= bHi || bLo < 1 {
		return
	}
	var energy float64
	for i := range a.azBuf {
		a.azBuf[i] = 0
	}
	for i := bLo; i <= bHi; i++ {
		c := a.scratchL[i] * cmplx.Conj(a.scratchR[i])
		a.azBuf[i] = c
		a.azBuf[winN-i] = cmplx.Conj(c)
		energy += real(a.scratchL[i])*real(a.scratchL[i]) + imag(a.scratchL[i])*imag(a.scratchL[i]) +
			real(a.scratchR[i])*real(a.scratchR[i]) + imag(a.scratchR[i])*imag(a.scratchR[i])
	}
	if energy < 1e-6 {
		return // effectively silent band: no evidence this window
	}
	a.fft.transform(a.azBuf, true)
	best, bestV := 0, math.Inf(-1)
	for lag := -maxLagN; lag <= maxLagN; lag++ {
		if v := real(a.azBuf[(lag+winN)%winN]); v > bestV {
			bestV = v
			best = lag
		}
	}
	y0 := real(a.azBuf[(best-1+winN)%winN])
	y1 := real(a.azBuf[(best+winN)%winN])
	y2 := real(a.azBuf[(best+1+winN)%winN])
	frac := 0.0
	if d := y0 - 2*y1 + y2; d != 0 {
		frac = 0.5 * (y0 - y2) / d
	}
	a.azLags = append(a.azLags, float64(best)+frac)
}

func (a *analyzer) finishDrBlock() {
	for c := 0; c < a.channels; c++ {
		// Factor 2 puts a full-scale sine at 0 dB RMS (DR spec Eq. 1).
		a.drRms2[c] = append(a.drRms2[c], 2*a.drSumSq[c]/float64(a.drBlockFill))
		a.drPeaks[c] = append(a.drPeaks[c], a.drBlockPeak[c])
		a.drSumSq[c] = 0
		a.drBlockPeak[c] = 0
	}
	a.drBlockFill = 0
}

func (a *analyzer) finishSubBlock() {
	a.subBlocks = append(a.subBlocks, a.subBlockEnergy/float64(a.subBlockFill*a.channels))
	a.subBlockEnergy = 0
	a.subBlockFill = 0
	if n := len(a.subBlocks); n >= 4 {
		a.gatingMeans = append(a.gatingMeans,
			(a.subBlocks[n-4]+a.subBlocks[n-3]+a.subBlocks[n-2]+a.subBlocks[n-1])/4)
	}
}

func db(v float64) float64 {
	if v <= 0 {
		return math.Inf(-1)
	}
	return 20 * math.Log10(v)
}

func (a *analyzer) finalize() *Result {
	nan := math.NaN()
	out := &Result{
		DR: nan, LUFS: nan, SamplePeakDb: nan, TruePeakDb: nan, RmsDb: nan,
		CrestDb: nan, Corr: nan, CorrHF: nan, AzimuthUs: nan, AzimuthConf: nan,
		CutoffHz: nan, CutoffSlope: nan, UltraDb: nan, NoiseFloorDb: nan,
		SampleRate: a.rate, Channels: a.channels,
	}
	if a.nSamples == 0 {
		return out
	}
	if a.drBlockFill >= a.rate/10 {
		a.finishDrBlock()
	}

	// --- TT DR ---
	{
		sum, counted := 0.0, 0
		for c := 0; c < a.channels; c++ {
			rms2 := append([]float64(nil), a.drRms2[c]...)
			peaks := append([]float64(nil), a.drPeaks[c]...)
			if len(rms2) == 0 {
				continue
			}
			sort.Sort(sort.Reverse(sort.Float64Slice(rms2)))
			sort.Sort(sort.Reverse(sort.Float64Slice(peaks)))
			N := int(0.2*float64(len(rms2)) + 0.5)
			if N < 1 {
				N = 1
			}
			acc := 0.0
			for i := 0; i < N; i++ {
				acc += rms2[i]
			}
			rmsTop := math.Sqrt(acc / float64(N))
			pk2 := peaks[0]
			if len(peaks) > 1 {
				pk2 = peaks[1]
			}
			if rmsTop <= 0 || pk2 <= 0 {
				continue
			}
			sum += 20 * math.Log10(pk2/rmsTop)
			counted++
		}
		if counted > 0 {
			out.DR = sum / float64(counted)
		}
	}

	// --- R128 integrated loudness ---
	{
		const offset = -0.691
		e2l := func(e float64) float64 { return offset + 10*math.Log10(e) }
		absSum, absN := 0.0, 0
		minBlock := math.Inf(1)
		for _, e := range a.gatingMeans {
			if e > 0 {
				if l := e2l(e); l > -70 {
					absSum += e
					absN++
				}
				if e < minBlock {
					minBlock = e
				}
			}
		}
		if absN > 0 {
			rel := e2l(absSum/float64(absN)) - 10
			relSum, relN := 0.0, 0
			for _, e := range a.gatingMeans {
				if e > 0 && e2l(e) > -70 && e2l(e) > rel {
					relSum += e
					relN++
				}
			}
			if relN > 0 {
				out.LUFS = e2l(relSum / float64(relN))
			}
		}
		if !math.IsInf(minBlock, 1) && minBlock > 0 {
			out.NoiseFloorDb = e2l(minBlock)
		}
	}

	// --- basics ---
	out.SamplePeakDb = db(a.samplePeak)
	tpk := 0.0
	for _, t := range a.tp {
		if t.peak > tpk {
			tpk = t.peak
		}
	}
	out.TruePeakDb = db(tpk)
	rms := math.Sqrt(a.sumSq / float64(a.nSamples))
	out.RmsDb = db(rms)
	if rms > 0 && a.samplePeak > 0 {
		out.CrestDb = db(a.samplePeak / rms)
	}
	out.DcOffset = a.sumDC / float64(a.nSamples)
	out.ClipRuns = a.clipRuns
	if a.sumLL > 0 && a.sumRR > 0 {
		out.Corr = a.sumLR / math.Sqrt(a.sumLL*a.sumRR)
	}

	// --- spectral measurements ---
	if a.nWin > 0 {
		a.spectral(out)
	}
	return out
}

func (a *analyzer) spectral(out *Result) {
	half := winN/2 + 1
	nyq := float64(a.rate) / 2
	binHz := nyq / float64(half-1)
	bin := func(hz float64) int {
		b := int(hz / binHz)
		if b < 0 {
			b = 0
		}
		if b > half-1 {
			b = half - 1
		}
		return b
	}

	// dB spectrum relative to its maximum, lightly smoothed.
	spec := make([]float64, half)
	maxP := 0.0
	for i, p := range a.psd {
		if p > maxP {
			maxP = p
		}
		spec[i] = p
	}
	if maxP <= 0 {
		return
	}
	dbs := make([]float64, half)
	for i := range spec {
		dbs[i] = 10 * math.Log10(spec[i]/maxP+1e-20)
	}
	smooth := make([]float64, half)
	for i := range dbs {
		lo, hi := i-3, i+3
		if lo < 0 {
			lo = 0
		}
		if hi > half-1 {
			hi = half - 1
		}
		s := 0.0
		for j := lo; j <= hi; j++ {
			s += dbs[j]
		}
		smooth[i] = s / float64(hi-lo+1)
	}

	// Plateau: median level over 1-8 kHz (or what exists of it).
	pLo, pHi := bin(1000), bin(math.Min(8000, nyq*0.8))
	if pHi <= pLo {
		return
	}
	window := append([]float64(nil), smooth[pLo:pHi+1]...)
	sort.Float64s(window)
	plateau := window[len(window)/2]

	// Cutoff: highest frequency still within 30 dB of the plateau.
	cut := -1
	for i := half - 2; i > pLo; i-- {
		if smooth[i] > plateau-30 {
			cut = i
			break
		}
	}
	if cut > 0 {
		out.CutoffHz = float64(cut) * binHz
		// Slope at the knee: between plateau-6 and plateau-30 crossings.
		k6 := cut
		for i := cut; i > pLo; i-- {
			if smooth[i] > plateau-6 {
				k6 = i
				break
			}
		}
		if k6 > 0 && cut > k6 {
			oct := math.Log2(float64(cut) / float64(k6))
			if oct > 0.01 {
				out.CutoffSlope = (smooth[k6] - smooth[cut]) / oct
			}
		}
	}
	if nyq > 17000 {
		uLo, uHi := bin(16000), half-1
		s := 0.0
		for i := uLo; i <= uHi; i++ {
			s += smooth[i]
		}
		out.UltraDb = s/float64(uHi-uLo+1) - plateau
	}

	if a.channels < 2 {
		return
	}

	// HF correlation (>8 kHz) from accumulated cross-spectra.
	hLo := bin(math.Min(8000, nyq*0.5))
	var reSum, xx, yy float64
	for i := hLo; i < half; i++ {
		reSum += real(a.sxy[i])
		xx += a.sxx[i]
		yy += a.syy[i]
	}
	if xx > 0 && yy > 0 {
		out.CorrHF = reSum / math.Sqrt(xx*yy)
	}

	// Azimuth: median of per-window HF lags; confidence = fraction of
	// windows agreeing with the median within one sample.
	if len(a.azLags) >= 10 {
		lags := append([]float64(nil), a.azLags...)
		sort.Float64s(lags)
		med := lags[len(lags)/2]
		agree := 0
		for _, l := range lags {
			if math.Abs(l-med) <= 1.0 {
				agree++
			}
		}
		out.AzimuthUs = med / float64(a.rate) * 1e6
		out.AzimuthConf = float64(agree) / float64(len(lags))
	}
}
