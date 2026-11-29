//go:build goexperiment.simd

package upscale

import (
	"image"
	"math/rand"
	"runtime"
	"testing"
)

// TestVectorMatchesScalar compares the vector EASU row with easuPixel on
// noise, edges and flat patches, for widths that are not multiples of the
// vector length.
func TestVectorMatchesScalar(t *testing.T) {
	if (runtime.GOARCH == "amd64" || runtime.GOARCH == "arm64") && !useVec() {
		t.Fatal("vector kernel unavailable on a SIMD architecture")
	}
	rng := rand.New(rand.NewSource(7))
	for _, c := range []struct{ sw, sh, ow, oh int }{{20, 14, 31, 21}, {17, 9, 17, 9}, {33, 12, 64, 24}, {5, 5, 9, 9}} {
		src := image.NewNRGBA(image.Rect(0, 0, c.sw, c.sh))
		for i := range src.Pix {
			switch {
			case i%97 < 30:
				src.Pix[i] = 128 // flat patches
			case i%2 == 0:
				src.Pix[i] = uint8(rng.Intn(256))
			default:
				src.Pix[i] = uint8(i)
			}
		}
		p := fromImage(src)
		ax, ay := newAxis(c.sw, c.ow), newAxis(c.sh, c.oh)
		dr, dg, db := make([]float32, c.ow), make([]float32, c.ow), make([]float32, c.ow)
		easu := newEasuVec(p, ax, c.ow)
		for oy := 0; oy < c.oh; oy++ {
			fy, py := int(ay.fp[oy]), ay.pp[oy]
			easu(fy, py, dr, dg, db)
			for ox := 0; ox < c.ow; ox++ {
				r, g, b := easuPixel(p, p.at(int(ax.fp[ox]), fy), ax.pp[ox], py)
				for _, d := range []float32{abs32(r - dr[ox]), abs32(g - dg[ox]), abs32(b - db[ox])} {
					if d > ErrorBound {
						t.Fatalf("%dx%d->%dx%d (%d,%d): vector differs from scalar by %g", c.sw, c.sh, c.ow, c.oh, ox, oy, d)
					}
				}
			}
		}
	}
}
