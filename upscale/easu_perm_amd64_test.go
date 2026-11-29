//go:build goexperiment.simd && amd64

package upscale

import (
	"image"
	"math/rand"
	"reflect"
	"simd"
	"testing"
)

// bandRowBuf returns a bandRow whose arrays have e.owp floats each.
func bandRowBuf(e *easuVec) *bandRow {
	var r bandRow
	buf := make([]float32, (nCh*4+3)*e.owp)
	for ch := range r.col {
		for d := range r.col[ch] {
			r.col[ch][d], buf = buf[:e.owp:e.owp], buf[e.owp:]
		}
	}
	for a := range r.an {
		r.an[a], buf = buf[:e.owp:e.owp], buf[e.owp:]
	}
	return &r
}

func TestPermGatherMatchesScalar(t *testing.T) {
	if !permOK() || simd.BroadcastFloat32s(0).Len() != 16 {
		t.Skip("no AVX-512")
	}
	rng := rand.New(rand.NewSource(3))
	for _, c := range []struct{ sw, sh, ow int }{{20, 6, 31}, {40, 6, 40}, {33, 6, 100}, {3, 3, 3}, {1, 1, 17}} {
		src := image.NewNRGBA(image.Rect(0, 0, c.sw, c.sh))
		rng.Read(src.Pix)
		p := fromImage(src)
		e := newEasuState(p, newAxis(c.sw, c.ow), c.ow)
		if reflect.ValueOf(e.gather).Pointer() == reflect.ValueOf(e.gatherScalar).Pointer() {
			t.Fatalf("%v: the permute gather was not chosen", c)
		}
		for y := -1; y <= c.sh; y++ {
			a, b := bandRowBuf(e), bandRowBuf(e)
			e.gather(a, p.at(0, y))
			e.gatherScalar(b, p.at(0, y))
			e.analyse(y)
			e.lerp(a)
			e.lerpScalar(b)
			// Only the real output columns matter; the lerp may differ in the last bit
			// (the vector one is not contracted into FMA, the scalar one may be).
			for ch := range a.col {
				for d := range a.col[ch] {
					if !reflect.DeepEqual(a.col[ch][d][:c.ow], b.col[ch][d][:c.ow]) {
						t.Fatalf("%v row %d: gather differs (channel %d, tap %d)", c, y, ch, d)
					}
				}
			}
			for k := range a.an {
				for ox := 0; ox < c.ow; ox++ {
					if d := abs32(a.an[k][ox] - b.an[k][ox]); d > 1e-5*(1+abs32(b.an[k][ox])) {
						t.Fatalf("%v row %d: lerp %d differs at %d by %g", c, y, k, ox, d)
					}
				}
			}
		}
	}
}

// The fallbacks: no AVX-512, another vector length, a table that steps by
// more than one source pixel per output pixel.
func TestPermGatherRefusals(t *testing.T) {
	e := &easuVec{n: 16, owp: 16, fx: make([]int32, 16)}
	for i := range e.fx {
		e.fx[i] = int32(2 * i)
	}
	save := permOK
	defer func() { permOK = save }()
	permOK = func() bool { return true }
	if g, _ := permGather(e); g != nil && simd.BroadcastFloat32s(0).Len() == 16 {
		t.Fatal("a table stepping by 2 was accepted")
	}
	e.n = 8
	if g, _ := permGather(e); g != nil {
		t.Fatal("8 lanes accepted")
	}
	e.n = 16
	permOK = func() bool { return false }
	if g, _ := permGather(e); g != nil {
		t.Fatal("accepted without AVX-512")
	}
	e.gather = nil
	usePerm(e)
	if e.gather != nil {
		t.Fatal("usePerm switched without AVX-512")
	}
}
