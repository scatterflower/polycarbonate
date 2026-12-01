package analyze

import "math"

// fft is an iterative radix-2 Cooley-Tukey over complex128, sized at
// construction. Plenty fast for analysis windows (8192) in a decode pass.
type fft struct {
	n       int
	rev     []int
	twiddle []complex128 // forward twiddles
}

func newFFT(n int) *fft {
	f := &fft{n: n, rev: make([]int, n), twiddle: make([]complex128, n/2)}
	bits := 0
	for 1<<bits < n {
		bits++
	}
	for i := 0; i < n; i++ {
		r := 0
		for b := 0; b < bits; b++ {
			if i&(1<<b) != 0 {
				r |= 1 << (bits - 1 - b)
			}
		}
		f.rev[i] = r
	}
	for i := 0; i < n/2; i++ {
		ang := -2 * math.Pi * float64(i) / float64(n)
		f.twiddle[i] = complex(math.Cos(ang), math.Sin(ang))
	}
	return f
}

// transform runs in place; inverse=true computes the unscaled inverse.
func (f *fft) transform(x []complex128, inverse bool) {
	n := f.n
	for i, r := range f.rev {
		if i < r {
			x[i], x[r] = x[r], x[i]
		}
	}
	for size := 2; size <= n; size <<= 1 {
		half := size / 2
		step := n / size
		for start := 0; start < n; start += size {
			for k := 0; k < half; k++ {
				w := f.twiddle[k*step]
				if inverse {
					w = complex(real(w), -imag(w))
				}
				a := x[start+k]
				b := x[start+k+half] * w
				x[start+k] = a + b
				x[start+k+half] = a - b
			}
		}
	}
}
