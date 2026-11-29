package upscale

import (
	"errors"
	"image"
	"math"
	"testing"
)

// callUpscale turns a panic into a test failure naming the guard, so that a
// missing refusal is reported by an assertion and not by luck.
func callUpscale(t *testing.T, src image.Image, w, h int, o *Options) (err error) {
	t.Helper()
	defer func() {
		if r := recover(); r != nil {
			t.Errorf("Upscale(%dx%d) panicked: %v", w, h, r)
			err = nil
		}
	}()
	_, err = Upscale(src, w, h, o)
	return err
}

func TestCheckSizes(t *testing.T) {
	bad := []struct {
		name           string
		sw, sh, ow, oh int
	}{
		{"zero sw", 0, 10, 20, 20}, {"zero sh", 10, 0, 20, 20}, {"zero ow", 10, 10, 0, 20}, {"zero oh", 10, 10, 20, 0},
		{"empty source", 0, 0, 0, 0}, {"empty width", 0, 10, 0, 10}, {"empty height", 10, 0, 10, 0},
		{"neg both", -1, -1, -1, -1}, {"neg sw", -1, 10, 20, 20}, {"neg sh", 10, -1, 20, 20}, {"neg ow", 10, 10, -20, 20}, {"neg oh", 10, 10, 20, -20},
		{"sw too wide", MaxDimension + 1, 1, MaxDimension + 1, 1},
		{"sh too tall", 1, MaxDimension + 1, 1, MaxDimension + 1},
		{"ow too wide", 10000, 1, MaxDimension + 1, 1},
		{"oh too tall", 1, 10000, 1, MaxDimension + 1},
		{"source pixels", 8000, 4200, 8000, 4200},
		{"output pixels", 8192, 4096, 16385, 8192},
		{"downscale w", 10, 10, 9, 10}, {"downscale h", 10, 10, 10, 9},
		{"scale w", 10, 10, 41, 10}, {"scale h", 10, 10, 10, 41},
	}
	for _, c := range bad {
		if err := checkSizes(c.sw, c.sh, c.ow, c.oh); !errors.Is(err, ErrSize) {
			t.Errorf("%s: err = %v", c.name, err)
		}
	}
	good := []struct{ sw, sh, ow, oh int }{
		{1, 1, 1, 1}, {10, 10, 40, 40}, {8192, 4096, 16384, 8192}, {MaxDimension / 4, 1, MaxDimension, 1},
		{1, 1, 4, 1},
	}
	for _, c := range good {
		if err := checkSizes(c.sw, c.sh, c.ow, c.oh); err != nil {
			t.Errorf("%v: %v", c, err)
		}
	}
}

func TestRefusalsAreErrorsNotPanics(t *testing.T) {
	src := image.NewGray(image.Rect(0, 0, 4, 4))
	if err := callUpscale(t, nil, 8, 8, nil); !errors.Is(err, ErrNilImage) {
		t.Errorf("nil: %v", err)
	}
	if err := callUpscale(t, src, 3, 8, nil); !errors.Is(err, ErrSize) {
		t.Errorf("size: %v", err)
	}
	if err := callUpscale(t, src, 8, 8, &Options{Sharpness: float32(math.NaN())}); !errors.Is(err, ErrSharp) {
		t.Errorf("NaN sharpness: %v", err)
	}
	if err := callUpscale(t, src, 8, 8, &Options{Sharpness: 65}); !errors.Is(err, ErrSharp) {
		t.Errorf("65: %v", err)
	}
	if err := callUpscale(t, src, 8, 8, &Options{Sharpness: 64}); err != nil {
		t.Errorf("64: %v", err)
	}
}

func TestQ8(t *testing.T) {
	nan := float32(math.NaN())
	for _, c := range []struct {
		in   float32
		want uint8
	}{
		{-1, 0}, {0, 0}, {nan, 0}, {1e-6, 0}, {0.5, 128}, {1.0 / 255, 1}, {254.4 / 255, 254}, {254.6 / 255, 255},
		{1, 255}, {1.0001, 255}, {7, 255},
	} {
		if got := q8(c.in); got != c.want {
			t.Errorf("q8(%v) = %d, want %d", c.in, got, c.want)
		}
	}
}

func TestNmaxIgnoresNaN(t *testing.T) {
	nan := float32(math.NaN())
	for _, c := range []struct{ a, b, want float32 }{
		{1, 2, 2}, {2, 1, 2}, {nan, 3, 3}, {3, nan, 3}, {-1, -2, -1},
	} {
		if got := nmax(c.a, c.b); got != c.want {
			t.Errorf("nmax(%v,%v) = %v", c.a, c.b, got)
		}
	}
}

// A black ring around a bright pixel makes RCAS divide by zero; the result
// must stay finite and sharpen the pixel, never turn into NaN.
func TestRCASBlackRingFinite(t *testing.T) {
	p := testImage("black", 9, 9, 1)
	run(p, 18, 18, 0, func(y int, r, g, b, a []float32) {
		for x := range r {
			for _, v := range []float32{r[x], g[x], b[x]} {
				if v != v || math.IsInf(float64(v), 0) {
					t.Fatalf("non-finite at %d,%d", x, y)
				}
			}
		}
	})
}

func TestAlphaRowPresence(t *testing.T) {
	for _, sharp := range []float32{-1, 0.5} {
		opaque := testImage("edges", 6, 6, 1)
		rows := 0
		run(opaque, 12, 12, sharp, func(y int, r, g, b, a []float32) {
			rows++
			if a != nil {
				t.Fatalf("opaque source produced an alpha row")
			}
		})
		if rows != 12 {
			t.Fatalf("rows = %d", rows)
		}
		withA := newPlanes(6, 6, true)
		for i := range withA.a {
			withA.a[i] = 0.5
		}
		withA.finish()
		rows = 0
		run(withA, 12, 12, sharp, func(y int, r, g, b, a []float32) {
			rows++
			if len(a) != 12 || a[3] != 0.5 {
				t.Fatalf("alpha row %v", a)
			}
		})
		if rows != 12 {
			t.Fatalf("rows = %d", rows)
		}
	}
}
