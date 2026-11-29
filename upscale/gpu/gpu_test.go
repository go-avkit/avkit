package gpu

import (
	"errors"
	"image"
	"image/color"
	"math"
	"math/rand"
	"os"
	"testing"

	"github.com/go-avkit/avkit/upscale"
	"github.com/go-avkit/avkit/upscale/fsrref"
)

// openOrSkip opens a Scaler, or skips the test visibly when the machine has
// no GPU; with AVKIT_GPU_REQUIRE=1 a missing GPU is a failure.
func openOrSkip(t testing.TB, opt *upscale.Options) *Scaler {
	t.Helper()
	s, err := OpenOptions(opt)
	if err != nil {
		if errors.Is(err, ErrUnsupported) {
			if os.Getenv("AVKIT_GPU_REQUIRE") == "1" {
				t.Fatalf("AVKIT_GPU_REQUIRE=1 but there is no GPU backend: %v", err)
			}
			t.Skipf("SKIPPED: no GPU backend here (%v)", err)
		}
		t.Fatal(err)
	}
	t.Logf("backend: %s", s.Backend())
	t.Cleanup(s.Close)
	return s
}

func TestOpenWithoutGPUIsUnsupported(t *testing.T) {
	s, err := Open()
	if err != nil {
		if !errors.Is(err, ErrUnsupported) {
			t.Fatalf("Open without a GPU: %v, want an error wrapping ErrUnsupported", err)
		}
		t.Logf("no GPU backend: %v", err)
		return
	}
	s.Close()
}

func testRGBA(kind string, w, h int, seed int64) *image.RGBA {
	rng := rand.New(rand.NewSource(seed))
	m := image.NewRGBA(image.Rect(0, 0, w, h))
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
				if x == w/2 && y == h/2 {
					r = 200
				}
			default: // white
				r, g, b = 255, 255, 255
				if x == w/2 && y == h/2 {
					g = 40
				}
			}
			m.SetRGBA(x, y, color.RGBA{r, g, b, 255})
		}
	}
	return m
}

func toRef(m *image.RGBA) *fsrref.Image {
	w, h := m.Rect.Dx(), m.Rect.Dy()
	r := fsrref.New(w, h)
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			o := m.PixOffset(x, y)
			r.Pix[y*w+x] = [3]float64{float64(float32(m.Pix[o]) / 255), float64(float32(m.Pix[o+1]) / 255), float64(float32(m.Pix[o+2]) / 255)}
		}
	}
	return r
}

type pair struct{ sw, sh, ow, oh int }

var (
	oracleKinds = []string{"noise", "edges", "gradient", "black", "white"}
	oracleSizes = []pair{{33, 21, 33, 21}, {40, 30, 60, 45}, {37, 29, 74, 58}, {24, 24, 41, 47}, {50, 20, 65, 22}}
	oracleStops = []float64{-1, 0, 0.2, 1.5}
)

// TestOracle holds the float result of the GPU, read back before the 8-bit
// quantisation, to upscale.ErrorBound of the float64 oracle.
func TestOracle(t *testing.T) {
	worst, total, bad := 0.0, 0, 0
	for _, stop := range oracleStops {
		s := openOrSkip(t, &upscale.Options{Sharpness: float32(stop)})
		for _, kind := range oracleKinds {
			for _, sz := range oracleSizes {
				src := testRGBA(kind, sz.sw, sz.sh, 7)
				want := fsrref.Upscale(toRef(src), sz.ow, sz.oh, stop)
				if err := s.prepare(sz.ow, sz.oh, src, true); err != nil {
					t.Fatal(err)
				}
				got := floatsOf(s.b.out())
				for i := range want.Pix {
					for q := 0; q < 3; q++ {
						d := math.Abs(float64(got[4*i+q]) - want.Pix[i][q])
						total++
						if d > upscale.ErrorBound {
							bad++
							if bad <= 8 {
								t.Logf("%s %v stops=%v px %d ch %d: got %v want %v", kind, sz, stop, i, q, got[4*i+q], want.Pix[i][q])
							}
						} else if d > worst {
							worst = d
						}
					}
				}
			}
		}
		s.Close()
	}
	t.Logf("%s: max error %.3g over %d samples, %d above %g", "gpu", worst, total, bad, upscale.ErrorBound)
	if bad != 0 {
		t.Fatalf("%d samples exceed the error bound %g", bad, upscale.ErrorBound)
	}
}

// TestBytesAgainstCPU: the bytes of the GPU and of the CPU port agree to one
// level (the CPU result is itself within the bound of the oracle).
func TestBytesAgainstCPU(t *testing.T) {
	s := openOrSkip(t, nil)
	for _, kind := range oracleKinds {
		for _, sz := range oracleSizes {
			src := testRGBA(kind, sz.sw, sz.sh, 3)
			want, err := upscale.Upscale(src, sz.ow, sz.oh, nil)
			if err != nil {
				t.Fatal(err)
			}
			got := image.NewRGBA(image.Rect(0, 0, sz.ow, sz.oh))
			if err := s.Upscale(got, src); err != nil {
				t.Fatal(err)
			}
			far := 0
			for i := range want.Pix {
				if d := int(want.Pix[i]) - int(got.Pix[i]); d > 1 || d < -1 {
					far++
				}
			}
			// A quantisation edge may flip; two levels apart never.
			if far != 0 {
				t.Errorf("%s %v: %d bytes differ from the CPU result by more than one level", kind, sz, far)
			}
		}
	}
}

func TestYCbCrAgainstCPU(t *testing.T) {
	s := openOrSkip(t, nil)
	src := image.NewYCbCr(image.Rect(0, 0, 64, 36), image.YCbCrSubsampleRatio420)
	rng := rand.New(rand.NewSource(1))
	for i := range src.Y {
		src.Y[i] = uint8(rng.Intn(256))
	}
	for i := range src.Cb {
		src.Cb[i], src.Cr[i] = uint8(rng.Intn(256)), uint8(rng.Intn(256))
	}
	want, err := upscale.Upscale(src, 96, 54, nil)
	if err != nil {
		t.Fatal(err)
	}
	got := image.NewRGBA(image.Rect(0, 0, 96, 54))
	if err := s.Upscale(got, src); err != nil {
		t.Fatal(err)
	}
	for i := range want.Pix {
		if d := int(want.Pix[i]) - int(got.Pix[i]); d > 1 || d < -1 {
			t.Fatalf("byte %d: gpu %d cpu %d", i, got.Pix[i], want.Pix[i])
		}
	}
}

func TestRefusals(t *testing.T) {
	s := openOrSkip(t, nil)
	dst := image.NewRGBA(image.Rect(0, 0, 20, 20))
	if err := s.Upscale(dst, nil); !errors.Is(err, upscale.ErrNilImage) {
		t.Errorf("nil source: %v", err)
	}
	if err := s.Upscale(nil, testRGBA("noise", 10, 10, 1)); !errors.Is(err, upscale.ErrNilImage) {
		t.Errorf("nil destination: %v", err)
	}
	if err := s.Upscale(image.NewRGBA(image.Rect(0, 0, 5, 5)), testRGBA("noise", 10, 10, 1)); !errors.Is(err, upscale.ErrSize) {
		t.Errorf("downscale: %v", err)
	}
	a := testRGBA("noise", 10, 10, 1)
	a.Pix[3] = 10
	if err := s.Upscale(dst, a); !errors.Is(err, ErrAlpha) {
		t.Errorf("alpha source: %v, want ErrAlpha", err)
	}
	s.Close()
	s.Close()
	if err := s.Upscale(dst, testRGBA("noise", 10, 10, 1)); !errors.Is(err, ErrClosed) {
		t.Errorf("closed: %v", err)
	}
}

func TestBadSharpness(t *testing.T) {
	if _, err := OpenOptions(&upscale.Options{Sharpness: float32(math.NaN())}); !errors.Is(err, upscale.ErrSharp) {
		t.Errorf("NaN sharpness: %v", err)
	}
}

func TestGeometryChangeReusesScaler(t *testing.T) {
	s := openOrSkip(t, nil)
	for _, sz := range []pair{{20, 20, 30, 30}, {20, 20, 40, 40}, {30, 20, 30, 20}, {20, 20, 30, 30}} {
		dst := image.NewRGBA(image.Rect(0, 0, sz.ow, sz.oh))
		if err := s.Upscale(dst, testRGBA("edges", sz.sw, sz.sh, 1)); err != nil {
			t.Fatalf("%v: %v", sz, err)
		}
	}
}
