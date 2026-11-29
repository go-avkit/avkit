//go:build goexperiment.simd

package upscale

import (
	"math/rand"
	"testing"
)

// TestRCASVectorMatchesScalar compares the vector RCAS row with rcasRow,
// including black rings (0*inf = NaN in the lobe) and widths that are not
// multiples of the vector length.
func TestRCASVectorMatchesScalar(t *testing.T) {
	rng := rand.New(rand.NewSource(11))
	fill := func(w int) rowBuf {
		r := newRow(w)
		for i := 0; i < w; i++ {
			for _, c := range [][]float32{r.r, r.g, r.b} {
				switch rng.Intn(4) {
				case 0:
					c[i] = 0
				case 1:
					c[i] = 1
				default:
					c[i] = rng.Float32()
				}
			}
		}
		return r
	}
	for _, w := range []int{0, 1, 2, 3, 7, 16, 33, 100} {
		u, m, d := fill(w), fill(w), fill(w)
		got, want := newRow(w), newRow(w)
		rcasRowVec(w, 0.5, u, m, d, got)
		rcasRow(w, 0, w, 0.5, u.r, u.g, u.b, m.r, m.g, m.b, d.r, d.g, d.b, want.r, want.g, want.b)
		for x := 0; x < w; x++ {
			for _, p := range [][2]float32{{got.r[x], want.r[x]}, {got.g[x], want.g[x]}, {got.b[x], want.b[x]}} {
				if !(abs32(p[0]-p[1]) <= ErrorBound) {
					t.Fatalf("w=%d x=%d: vector %g, scalar %g", w, x, p[0], p[1])
				}
			}
		}
	}
}
