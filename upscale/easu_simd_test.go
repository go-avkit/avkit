//go:build goexperiment.simd

package upscale

import (
	"bytes"
	"image"
	"math"
	"math/rand"
	"runtime"
	"testing"
)

// TestPackOpaqueVec checks the vector RGBA packing against the scalar one on
// values around every quantisation edge, NaN and infinities, for lengths on
// both sides of the vector length.
func TestPackOpaqueVec(t *testing.T) {
	special := []float32{0, 1, -1, 0.5, 2, float32(math.NaN()), float32(math.Inf(1)), float32(math.Inf(-1)), 1.0 / 255, 0.5 / 255, 254.5 / 255, 1e-9, -1e-9}
	for n := 0; n <= 40; n++ {
		r, g, b := make([]float32, n), make([]float32, n), make([]float32, n)
		for i := range r {
			r[i], g[i], b[i] = special[i%len(special)], special[(i+3)%len(special)], float32(i)/float32(max(n-1, 1))
		}
		want, got := make([]byte, 4*n), make([]byte, 4*n)
		packOpaque(want, r, g, b)
		packOpaqueVec(got, r, g, b)
		if !bytes.Equal(got, want) {
			t.Fatalf("n=%d: vector packing %v differs from scalar %v", n, got, want)
		}
	}
}

// TestLumaVec: the vector luma has the bits of the scalar one (halving is
// exact), for lengths on both sides of the vector length.
func TestLumaVec(t *testing.T) {
	rng := rand.New(rand.NewSource(11))
	for n := 0; n <= 70; n++ {
		r, g, b := make([]float32, n), make([]float32, n), make([]float32, n)
		for i := range r {
			r[i], g[i], b[i] = rng.Float32(), rng.Float32(), rng.Float32()
		}
		want, got := make([]float32, n), make([]float32, n)
		lumaRow(want, r, g, b)
		lumaRowVec(got, r, g, b)
		for i := range want {
			if math.Float32bits(got[i]) != math.Float32bits(want[i]) {
				t.Fatalf("n=%d i=%d: vector %v, scalar %v", n, i, got[i], want[i])
			}
		}
	}
}

// TestScalarKernelsStillRun swaps the scalar kernels back in, so that the
// vector lane's coverage gate also covers the fallback used on hardware
// without a wide enough vector, and checks both pipelines agree to one level.
func TestScalarKernelsStillRun(t *testing.T) {
	src := image.NewNRGBA(image.Rect(0, 0, 23, 13))
	for i := range src.Pix {
		src.Pix[i] = uint8(i*7) | 0x80*uint8(i%4/3)
	}
	vec, err := Upscale(src, 35, 20, nil)
	if err != nil {
		t.Fatal(err)
	}
	e, r, p := newEasuFn, rcasRowFn, packOpaqueFn
	defer func() { newEasuFn, rcasRowFn, packOpaqueFn = e, r, p }()
	newEasuFn, rcasRowFn, packOpaqueFn = newEasuScalar, rcasRowScalar, packOpaque
	sc, err := Upscale(src, 35, 20, nil)
	if err != nil {
		t.Fatal(err)
	}
	for i := range vec.Pix {
		if d := int(vec.Pix[i]) - int(sc.Pix[i]); d < -1 || d > 1 {
			t.Fatalf("byte %d: vector %d, scalar %d", i, vec.Pix[i], sc.Pix[i])
		}
	}
}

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
