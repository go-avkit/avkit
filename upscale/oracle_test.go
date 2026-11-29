package upscale

import (
	"math"
	"math/rand"
	"testing"

	"github.com/go-avkit/avkit/upscale/fsrref"
)

// The oracle is fsrref: an independent float64 transliteration of FsrEasuF
// and FsrRcasF from ffx_fsr1.h, sharing no code with the float32 paths.

// testImage builds a deterministic 8-bit-valued image of the given kind.
func testImage(kind string, w, h int, seed int64) *planes {
	rng := rand.New(rand.NewSource(seed))
	p := newPlanes(w, h, false)
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			var r, g, b uint8
			switch kind {
			case "noise":
				r, g, b = uint8(rng.Intn(256)), uint8(rng.Intn(256)), uint8(rng.Intn(256))
			case "edges":
				v := uint8(0)
				if (x/5+y/7)%2 == 0 || (x-y)%9 == 0 {
					v = 255
				}
				r, g, b = v, v/2, 255-v
			case "gradient":
				r, g, b = uint8(x*255/max(w-1, 1)), uint8(y*255/max(h-1, 1)), uint8((x+y)&255)
			case "black":
				r, g, b = 0, 0, 0
				if x == w/2 && y == h/2 {
					r = 200
				}
			default: // "white"
				r, g, b = 255, 255, 255
				if x == w/2 && y == h/2 {
					g = 40
				}
			}
			i := p.at(x, y)
			p.r[i], p.g[i], p.b[i] = lut8[r], lut8[g], lut8[b]
		}
	}
	p.finish()
	return p
}

func (p *planes) to64() *fsrref.Image {
	m := fsrref.New(p.w, p.h)
	for y := 0; y < p.h; y++ {
		for x := 0; x < p.w; x++ {
			i := p.at(x, y)
			m.Pix[y*p.w+x] = [3]float64{float64(p.r[i]), float64(p.g[i]), float64(p.b[i])}
		}
	}
	return m
}

type pair struct{ sw, sh, ow, oh int }

var (
	oracleKinds = []string{"noise", "edges", "gradient", "black", "white"}
	oracleSizes = []pair{{33, 21, 33, 21}, {40, 30, 60, 45}, {37, 29, 74, 58}, {24, 24, 41, 47}, {50, 20, 65, 22}}
	oracleStops = []float64{-1, 0, 0.2, 1.5}
)

// TestOracle holds the float32 pipeline to ErrorBound against fsrref, for
// one worker and for several (the bands must not change a single value).
func TestOracle(t *testing.T) {
	for _, workers := range []int{1, 3} {
		worst := 0.0
		var flips int
		total := 0
		for _, kind := range oracleKinds {
			for _, sz := range oracleSizes {
				for _, sharp := range oracleStops {
					p := testImage(kind, sz.sw, sz.sh, 7)
					want := fsrref.Upscale(p.to64(), sz.ow, sz.oh, sharp)
					got := fsrref.New(sz.ow, sz.oh)
					runWorkers(p, sz.ow, sz.oh, float32(sharp), workers, func(y int, r, g, b, _ []float32) {
						for x := 0; x < sz.ow; x++ {
							got.Pix[y*sz.ow+x] = [3]float64{float64(r[x]), float64(g[x]), float64(b[x])}
						}
					})
					for i := range want.Pix {
						for q := 0; q < 3; q++ {
							d := math.Abs(got.Pix[i][q] - want.Pix[i][q])
							total++
							if d > ErrorBound {
								flips++
								if flips <= 5 {
									t.Logf("%s %v sharp=%v px %d ch %d: got %v want %v", kind, sz, sharp, i, q, got.Pix[i][q], want.Pix[i][q])
								}
							} else if d > worst {
								worst = d
							}
						}
					}
				}
			}
		}
		t.Logf("workers=%d: max in-bound error %.3g over %d samples; %d outside %g", workers, worst, total, flips, ErrorBound)
		if flips != 0 {
			t.Fatalf("workers=%d: %d samples exceed the stated error bound %g", workers, flips, ErrorBound)
		}
	}
}
