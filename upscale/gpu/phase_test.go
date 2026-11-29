package gpu

import (
	"image"
	"math"
	"testing"

	"github.com/go-avkit/avkit/upscale"
	"github.com/go-avkit/avkit/upscale/fsrref"
)

// TestPhaseTies is upscale's TestPhaseTies on the GPU: when the two sizes,
// reduced, are both odd, the source position of every other output sample is an
// integer, and a float floor picks a footprint one sample off on a saturated
// diagonal edge (0.064 measured). The kernels read the position from a table
// computed in integers; no sample may be outside upscale.ErrorBound.
func TestPhaseTies(t *testing.T) {
	for _, stop := range []float64{-1, 0.2} {
		s := openOrSkip(t, &upscale.Options{Sharpness: float32(stop)})
		for _, c := range []pair{{16, 16, 48, 48}, {21, 15, 35, 25}, {16, 16, 32, 32}, {9, 7, 15, 21}, {640, 8, 1920, 24}} {
			src := image.NewRGBA(image.Rect(0, 0, c.sw, c.sh))
			for y := 0; y < c.sh; y++ {
				for x := 0; x < c.sw; x++ {
					v := uint8(0)
					if x*3 > y*2+c.sw/4 {
						v = 255
					}
					o := src.PixOffset(x, y)
					src.Pix[o], src.Pix[o+1], src.Pix[o+2], src.Pix[o+3] = v, 0, 255, 255
				}
			}
			want := fsrref.Upscale(toRef(src), c.ow, c.oh, stop)
			if err := s.prepare(c.ow, c.oh, src, true); err != nil {
				t.Fatal(err)
			}
			got := floatsOf(s.b.out())
			worst, outside := 0.0, 0
			for i := range want.Pix {
				for q := 0; q < 3; q++ {
					d := math.Abs(float64(got[4*i+q]) - want.Pix[i][q])
					worst = math.Max(worst, d)
					if d > upscale.ErrorBound {
						outside++
					}
				}
			}
			t.Logf("stops %v %v: worst %.3g, %d of %d outside %g", stop, c, worst, outside, 3*len(want.Pix), upscale.ErrorBound)
			if outside != 0 {
				t.Errorf("stops %v %v: %d samples outside the bound, worst %g", stop, c, outside, worst)
			}
		}
		s.Close()
	}
}

// TestPhaseTable: the table is fsrref.Phase, floor then fraction, columns then
// rows.
func TestPhaseTable(t *testing.T) {
	tab := phaseTable(16, 9, 48, 21)
	if len(tab) != 2*(48+21) {
		t.Fatalf("%d entries", len(tab))
	}
	for _, c := range []struct{ in, out, i, at int }{{16, 48, 0, 0}, {16, 48, 47, 47}, {9, 21, 0, 48}, {9, 21, 20, 48 + 20}} {
		f, n, d := fsrref.Phase(c.in, c.out, c.i)
		if tab[2*c.at] != float32(f) || tab[2*c.at+1] != float32(float64(n)/float64(d)) {
			t.Errorf("%d->%d sample %d: %v %v, want %d %d/%d", c.in, c.out, c.i, tab[2*c.at], tab[2*c.at+1], f, n, d)
		}
	}
	if tab[0] != -1 {
		t.Errorf("first sample lies before the source: floor %v, want -1", tab[0])
	}
}
