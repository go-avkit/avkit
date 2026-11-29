package upscale

import (
	"bytes"
	"errors"
	"image"
	"image/color"
	"math"
	"math/rand"
	"testing"
)

// anyImage hides the concrete type of an image, so that it takes the generic
// path; with opaque set it also answers Opaque.
type anyImage struct{ image.Image }

type anyOpaque struct{ anyImage }

func (anyOpaque) Opaque() bool { return true }

// scalerSources is one picture of every kind the conversion distinguishes.
func scalerSources(seed int64) map[string]image.Image {
	rng := rand.New(rand.NewSource(seed))
	const w, h = 37, 23
	fill := func(pix []uint8) {
		for i := range pix {
			pix[i] = uint8(rng.Intn(256))
		}
	}
	ycc := image.NewYCbCr(image.Rect(0, 0, w, h), image.YCbCrSubsampleRatio420)
	fill(ycc.Y)
	fill(ycc.Cb)
	fill(ycc.Cr)
	gray := image.NewGray(image.Rect(0, 0, w, h))
	fill(gray.Pix)
	nrgba := image.NewNRGBA(image.Rect(0, 0, w, h))
	fill(nrgba.Pix)
	opaque := image.NewNRGBA(image.Rect(0, 0, w, h))
	fill(opaque.Pix)
	for i := 3; i < len(opaque.Pix); i += 4 {
		opaque.Pix[i] = 255
	}
	rgba := image.NewRGBA(image.Rect(0, 0, w, h)) // premultiplied, with alpha 0, partial and 255
	for i := 0; i < len(rgba.Pix); i += 4 {
		a := []uint8{0, 255, uint8(rng.Intn(256))}[rng.Intn(3)]
		rgba.Pix[i+3] = a
		for c := 0; c < 3; c++ {
			rgba.Pix[i+c] = uint8(rng.Intn(int(a) + 1))
		}
	}
	return map[string]image.Image{
		"ycbcr": ycc, "gray": gray, "nrgba": nrgba, "nrgba-opaque": opaque, "rgba": rgba,
		"generic": anyImage{nrgba}, "generic-opaque": anyOpaque{anyImage{opaque}},
	}
}

// TestWorkersSameBytes asserts the contract of Options.Workers: the picture
// is the same, byte for byte, for any number of bands, with and without RCAS.
func TestWorkersSameBytes(t *testing.T) {
	for name, src := range scalerSources(3) {
		for _, sharp := range []float32{-1, 0, 0.2} {
			want, err := Upscale(src, 61, 40, &Options{Sharpness: sharp, Workers: 1})
			if err != nil {
				t.Fatal(err)
			}
			for _, workers := range []int{0, -3, 2, 3, 7, 16, 40, 41, 100000} {
				got, err := Upscale(src, 61, 40, &Options{Sharpness: sharp, Workers: workers})
				if err != nil {
					t.Fatal(err)
				}
				if !bytes.Equal(got.Pix, want.Pix) {
					t.Fatalf("%s sharp=%v: %d workers give another picture than one", name, sharp, workers)
				}
			}
		}
	}
}

// TestScalerReuse runs pictures of changing content, kind and size through
// one Scaler and compares each with a fresh Upscale: nothing of a previous
// picture (cached rows, alpha, un-premultiplied colour) may leak into the next.
func TestScalerReuse(t *testing.T) {
	for _, workers := range []int{1, 4} {
		opt := &Options{Sharpness: 0.2, Workers: workers}
		s := NewScaler(opt)
		a, b := scalerSources(1), scalerSources(2)
		steps := []struct {
			src  image.Image
			w, h int
		}{
			{a["ycbcr"], 55, 35}, {b["ycbcr"], 55, 35}, // same geometry, new content
			{a["rgba"], 55, 35}, {b["rgba"], 55, 35}, // alpha appears; transparent pixels move
			{b["nrgba-opaque"], 55, 35}, // alpha goes
			{a["gray"], 74, 46},         // output size changes
			{a["generic"], 74, 46}, {b["generic-opaque"], 74, 46},
		}
		for i, st := range steps {
			want, err := Upscale(st.src, st.w, st.h, opt)
			if err != nil {
				t.Fatal(err)
			}
			got := image.NewRGBA(image.Rect(0, 0, st.w, st.h))
			if err := s.Upscale(got, st.src); err != nil {
				t.Fatal(err)
			}
			if !bytes.Equal(got.Pix, want.Pix) {
				t.Fatalf("workers=%d step %d: a reused Scaler gives another picture than a fresh one", workers, i)
			}
		}
	}
}

// TestScalerSubImageDst writes into a window of a larger picture and checks
// that nothing outside the window is touched.
func TestScalerSubImageDst(t *testing.T) {
	src := scalerSources(5)["ycbcr"]
	want, err := Upscale(src, 50, 30, nil)
	if err != nil {
		t.Fatal(err)
	}
	big := image.NewRGBA(image.Rect(0, 0, 70, 50))
	for i := range big.Pix {
		big.Pix[i] = 0x5a
	}
	win := big.SubImage(image.Rect(11, 7, 61, 37)).(*image.RGBA)
	if err := NewScaler(nil).Upscale(win, src); err != nil {
		t.Fatal(err)
	}
	for y := 0; y < 50; y++ {
		for x := 0; x < 70; x++ {
			got := big.RGBAAt(x, y)
			exp := color.RGBA{0x5a, 0x5a, 0x5a, 0x5a}
			if image.Pt(x, y).In(win.Rect) {
				exp = want.RGBAAt(x-11, y-7)
			}
			if got != exp {
				t.Fatalf("(%d,%d): got %v, want %v", x, y, got, exp)
			}
		}
	}
}

// TestScalerRefusals: every refusal of Upscale is one of Scaler.Upscale too.
func TestScalerRefusals(t *testing.T) {
	src := image.NewGray(image.Rect(0, 0, 8, 8))
	dst := image.NewRGBA(image.Rect(0, 0, 12, 12))
	if err := NewScaler(nil).Upscale(nil, src); !errors.Is(err, ErrNilImage) {
		t.Errorf("nil dst: %v", err)
	}
	if err := NewScaler(nil).Upscale(dst, nil); !errors.Is(err, ErrNilImage) {
		t.Errorf("nil src: %v", err)
	}
	if err := NewScaler(nil).Upscale(image.NewRGBA(image.Rect(0, 0, 4, 4)), src); !errors.Is(err, ErrSize) {
		t.Errorf("downscale: %v", err)
	}
	if err := NewScaler(&Options{Sharpness: float32(math.NaN())}).Upscale(dst, src); !errors.Is(err, ErrSharp) {
		t.Errorf("NaN sharpness: %v", err)
	}
}

// TestSrcKind: an image that says it is opaque gets no alpha plane, one that
// says nothing gets one, and only the standard types are read concurrently.
func TestSrcKind(t *testing.T) {
	s := scalerSources(4)
	for name, want := range map[string][2]bool{
		"ycbcr": {false, true}, "gray": {false, true}, "nrgba": {true, true}, "nrgba-opaque": {false, true},
		"rgba": {true, true}, "generic": {true, false}, "generic-opaque": {false, false},
	} {
		if alpha, conc := srcKind(s[name]); alpha != want[0] || conc != want[1] {
			t.Errorf("%s: alpha %v concurrent %v, want %v", name, alpha, conc, want)
		}
	}
}

// TestScalerAllocatesNothing: after the first frame of a geometry, a frame
// costs no allocation, on one worker and on several.
func TestScalerAllocatesNothing(t *testing.T) {
	src := scalerSources(9)["ycbcr"]
	dst := image.NewRGBA(image.Rect(0, 0, 64, 40))
	for _, workers := range []int{1, 4} {
		s := NewScaler(&Options{Sharpness: 0.2, Workers: workers})
		if err := s.Upscale(dst, src); err != nil {
			t.Fatal(err)
		}
		if n := testing.AllocsPerRun(20, func() { _ = s.Upscale(dst, src) }); n != 0 {
			t.Errorf("workers=%d: %v allocations per frame, want 0", workers, n)
		}
	}
}
