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

// TestOracleLowContrast states what ErrorBound does NOT cover. On noise of at
// most 3 levels of 255 around a base, a fraction of the samples differs from
// the oracle by more than the bound: 0.9 % of 1.2 million when measured, by
// up to 4.7e-3. The cause is not established (the edge analysis divides
// differences of nearly equal lumas, which is the suspect; go-avkit/avkit#141
// carries it); what holds, and is asserted, is that EASU clamps to the four
// nearest source pixels in both computations, so no sample is off by more
// than the local range of 3 levels, and that the fraction stays under 3 %.
func TestOracleLowContrast(t *testing.T) {
	rng := rand.New(rand.NewSource(1))
	worst, outside, total := 0.0, 0, 0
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
		w, o, n := against(p, ow, oh)
		worst, outside, total = max(worst, w), outside+o, total+n
	}
	t.Logf("low contrast: worst %.3g, %d of %d outside %g", worst, outside, total, ErrorBound)
	if local := 3.0/255 + ErrorBound; worst > local {
		t.Errorf("worst error %g exceeds the local range %g", worst, local)
	}
	if 100*outside > 3*total {
		t.Errorf("%d of %d samples outside the bound, more than 3 %%", outside, total)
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
