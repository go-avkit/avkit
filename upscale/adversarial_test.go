package upscale

import (
	"errors"
	"image"
	"math"
	"math/rand"
	"testing"

	"github.com/go-avkit/avkit/upscale/fsrref"
)

// against returns the worst difference from the oracle of EASU alone, and how
// many samples lie outside ErrorBound, of how many.
func against(p *planes, ow, oh int) (worst float64, outside, total int) {
	want := fsrref.Upscale(p.to64(), ow, oh, -1)
	runWorkers(p, ow, oh, -1, 1, func(y int, r, g, b, _ []float32) {
		for x := 0; x < ow; x++ {
			for q, v := range [3]float32{r[x], g[x], b[x]} {
				d := math.Abs(float64(v) - want.Pix[y*ow+x][q])
				total++
				worst = max(worst, d)
				if d > ErrorBound {
					outside++
				}
			}
		}
	})
	return
}

// TestPhaseTies: when the two sizes, reduced, are both odd, the position of
// every other output sample in the source is an integer. Computed in floats,
// a float32 and a float64 floor disagreed there and picked footprints one
// sample apart: a saturated diagonal edge at 3x was off by 0.064 (found by
// review of go-avkit/avkit#149; 640x360 to 1920x1080 is such a ratio). The
// position is an integer computation now, here and in the oracle.
func TestPhaseTies(t *testing.T) {
	for _, c := range []pair{{16, 16, 48, 48}, {21, 15, 35, 25}, {16, 16, 32, 32}, {9, 7, 15, 21}} {
		p := newPlanes(c.sw, c.sh, false)
		for y := 0; y < c.sh; y++ {
			for x := 0; x < c.sw; x++ {
				v := uint8(0)
				if x*3 > y*2+c.sw/4 {
					v = 255
				}
				i := p.at(x, y)
				p.r[i], p.g[i], p.b[i] = lut8[v], lut8[0], lut8[255]
			}
		}
		p.finish()
		worst, outside, total := against(p, c.ow, c.oh)
		t.Logf("%v: worst %.3g, %d of %d outside %g", c, worst, outside, total, ErrorBound)
		if outside != 0 {
			t.Errorf("%v: %d samples outside the bound, worst %g", c, outside, worst)
		}
	}
}

// degenerateTol is the size under which a difference of two lumas is rounding
// noise rather than signal: float32 rounds a luma by up to 6e-8, and the
// smallest real step of 8-bit content is 1/510 = 2e-3.
const degenerateTol = 1e-5

// degenerate reports whether the edge analysis of the output sample whose "f"
// tap is (X, Y) is ill-conditioned: for one of the four bilinear corners, one
// axis, the denominator max(|d-c|, |c-b|) of FsrEasuSetF is under degenerateTol
// in one precision and not exactly zero in the other (or tiny in both). The
// ratio |d-b| / that denominator is then 0/0 and each precision answers
// differently; where the denominator is exactly zero in both, the ratio is a
// well defined 0 and the sample is not degenerate.
func degenerate(p *planes, m *fsrref.Image, X, Y int) bool {
	L := func(x, y int) float64 {
		c := m.At(x, y)
		return c[2]*0.5 + (c[0]*0.5 + c[1])
	}
	for _, c := range [4][2]int{{0, 0}, {1, 0}, {0, 1}, {1, 1}} {
		x, y := X+c[0], Y+c[1]
		i, s, l := p.at(x, y), p.stride, p.l
		for _, v := range [2][2]float64{
			{math.Max(math.Abs(L(x+1, y)-L(x, y)), math.Abs(L(x, y)-L(x-1, y))), float64(fmax(abs32(l[i+1]-l[i]), abs32(l[i]-l[i-1])))},
			{math.Max(math.Abs(L(x, y+1)-L(x, y)), math.Abs(L(x, y)-L(x, y-1))), float64(fmax(abs32(l[i+s]-l[i]), abs32(l[i]-l[i-s])))},
		} {
			if max(v[0], v[1]) > 0 && min(v[0], v[1]) < degenerateTol {
				return true
			}
		}
	}
	return false
}

// TestOracleLowContrast states, and asserts, what ErrorBound covers on noise
// of at most 3 levels of 255 around a base (go-avkit/avkit#141). The behaviour
// is present since v0.21.0, on the scalar and the vector paths alike: the cause
// is the conditioning of FSR's edge analysis, not an arithmetic defect.
//
// EASU measures an edge by lenX = sat(|d-b| * rcp(max(|d-c|, |c-b|))), from the
// lumas of three neighbours. When three different colours share a luma (the
// luma of such 8-bit colours takes about 13 values), the denominator is zero in
// exact arithmetic, and so is the numerator: 0/0. The reference defines no
// answer; a precision answers with its rounding noise. The oracle sees the
// float32 colours in float64, where a tie is 7e-9 away from zero; the float32
// path rounds the same luma to exactly 0 or to a 6e-8 residue. Each then
// reports an edge strength anywhere in [0,1] (0 against 0.94 in the worst case
// found), which reshapes the kernel and moves the output, by at most the range
// of the colours EASU clamps to.
//
// The honest contract is therefore two parts, both asserted. A sample whose
// analysis is well conditioned is within ErrorBound: this is the guard against
// a real arithmetic defect, which a single loose bound could not see (measured
// here: 1.13 million such samples, worst 3.4e-5). Any sample is within
// ErrorBound of the range of its four nearest source colours.
func TestOracleLowContrast(t *testing.T) {
	rng := rand.New(rand.NewSource(1))
	var well, ill, outWell, outIll int
	var worstWell, worstIll float64
	for it := 0; it < 200; it++ {
		sw, sh := 8+rng.Intn(30), 8+rng.Intn(30)
		ow, oh := sw+rng.Intn(2*sw), sh+rng.Intn(2*sh)
		p := newPlanes(sw, sh, false)
		base := uint8(rng.Intn(250))
		for y := 0; y < sh; y++ {
			for x := 0; x < sw; x++ {
				i := p.at(x, y)
				p.r[i], p.g[i], p.b[i] = lut8[base+uint8(rng.Intn(4))], lut8[base+uint8(rng.Intn(4))], lut8[base+uint8(rng.Intn(4))]
			}
		}
		p.finish()
		m := p.to64()
		want := fsrref.Upscale(m, ow, oh, -1)
		runWorkers(p, ow, oh, -1, 1, func(y int, r, g, b, _ []float32) {
			Y, _, _ := fsrref.Phase(sh, oh, y)
			for x := 0; x < ow; x++ {
				X, _, _ := fsrref.Phase(sw, ow, x)
				deg := degenerate(p, m, X, Y)
				for q, v := range [3]float32{r[x], g[x], b[x]} {
					d := math.Abs(float64(v) - want.Pix[y*ow+x][q])
					lo, hi := math.Inf(1), math.Inf(-1)
					for _, c := range [4][2]int{{0, 0}, {1, 0}, {0, 1}, {1, 1}} {
						lo, hi = min(lo, m.At(X+c[0], Y+c[1])[q]), max(hi, m.At(X+c[0], Y+c[1])[q])
					}
					if d > hi-lo+ErrorBound {
						t.Fatalf("(%d,%d) channel %d: error %g exceeds the range %g of the four nearest colours plus %g", x, y, q, d, hi-lo, ErrorBound)
					}
					if deg {
						ill++
						worstIll = max(worstIll, d)
						if d > ErrorBound {
							outIll++
						}
					} else {
						well++
						worstWell = max(worstWell, d)
						if d > ErrorBound {
							outWell++
						}
					}
				}
			}
		})
	}
	t.Logf("well conditioned: %d samples, worst %.3g, %d outside %g; degenerate: %d samples, worst %.3g, %d outside",
		well, worstWell, outWell, ErrorBound, ill, worstIll, outIll)
	if outWell != 0 {
		t.Errorf("%d of %d well-conditioned samples exceed ErrorBound (worst %g)", outWell, well, worstWell)
	}
	if ill == 0 || outIll == 0 {
		t.Errorf("the corpus no longer exercises degenerate samples (%d, %d outside): the test shows nothing", ill, outIll)
	}
}

// TestScalerRefusesShortDst: a destination whose buffer does not hold its
// rectangle, or whose stride is under a row, is refused before a worker
// writes outside it (a panic in a worker goroutine cannot be recovered).
func TestScalerRefusesShortDst(t *testing.T) {
	src := image.NewRGBA(image.Rect(0, 0, 8, 8))
	s := NewScaler(&Options{Sharpness: 0.2, Workers: 2})
	for name, dst := range map[string]*image.RGBA{
		"short buffer":   {Rect: image.Rect(0, 0, 16, 16), Stride: 64, Pix: make([]byte, 512)},
		"one byte short": {Rect: image.Rect(0, 0, 16, 16), Stride: 64, Pix: make([]byte, 15*64+63)},
		"zero stride":    {Rect: image.Rect(0, 0, 16, 16), Stride: 0, Pix: make([]byte, 1024)},
		"narrow stride":  {Rect: image.Rect(0, 0, 16, 16), Stride: 63, Pix: make([]byte, 1024)},
	} {
		if err := s.Upscale(dst, src); !errors.Is(err, ErrDst) {
			t.Errorf("%s: got %v, want ErrDst", name, err)
		}
	}
	// The exact size, with no slack after the last row, is accepted.
	exact := &image.RGBA{Rect: image.Rect(3, 5, 19, 21), Stride: 64, Pix: make([]byte, 15*64+64)}
	if err := s.Upscale(exact, src); err != nil {
		t.Fatal(err)
	}
}
