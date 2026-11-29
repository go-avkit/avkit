package upscale

import (
	"errors"
	"image"
	"image/color"
	"testing"
)

func TestFlatStaysFlat(t *testing.T) {
	src := image.NewRGBA(image.Rect(0, 0, 17, 11))
	for i := 0; i < len(src.Pix); i += 4 {
		src.Pix[i], src.Pix[i+1], src.Pix[i+2], src.Pix[i+3] = 90, 140, 200, 255
	}
	for _, opt := range []*Options{nil, {Sharpness: -1}, {Sharpness: 0}} {
		out, err := Upscale(src, 34, 22, opt)
		if err != nil {
			t.Fatal(err)
		}
		// RCAS resolves with FSR's medium-precision rcp approximation, which
		// can leave a flat area one level off (the oracle agrees); EASU alone
		// is exact.
		tol := 1
		if opt != nil && opt.Sharpness < 0 {
			tol = 0
		}
		near := func(a, b uint8) bool { return int(a)-int(b) <= tol && int(b)-int(a) <= tol }
		for i := 0; i < len(out.Pix); i += 4 {
			if !near(out.Pix[i], 90) || !near(out.Pix[i+1], 140) || !near(out.Pix[i+2], 200) || out.Pix[i+3] != 255 {
				t.Fatalf("pixel %d = %v", i/4, out.Pix[i:i+4])
			}
		}
	}
}

func TestYCbCrAllSubsamplings(t *testing.T) {
	for _, sr := range []image.YCbCrSubsampleRatio{
		image.YCbCrSubsampleRatio444, image.YCbCrSubsampleRatio422, image.YCbCrSubsampleRatio420,
		image.YCbCrSubsampleRatio440, image.YCbCrSubsampleRatio411, image.YCbCrSubsampleRatio410,
	} {
		m := image.NewYCbCr(image.Rect(0, 0, 21, 13), sr)
		for i := range m.Y {
			m.Y[i] = uint8(i * 7)
		}
		for i := range m.Cb {
			m.Cb[i], m.Cr[i] = uint8(100+i), uint8(160-i)
		}
		out, err := Upscale(m, 40, 26, nil)
		if err != nil {
			t.Fatalf("%v: %v", sr, err)
		}
		if out.Bounds() != image.Rect(0, 0, 40, 26) || !out.Opaque() {
			t.Fatalf("%v: bad output %v opaque=%v", sr, out.Bounds(), out.Opaque())
		}
	}
}

func TestSubImageOrigin(t *testing.T) {
	big := image.NewRGBA(image.Rect(0, 0, 64, 64))
	for i := range big.Pix {
		big.Pix[i] = uint8(i * 31)
	}
	sub := big.SubImage(image.Rect(10, 12, 40, 44)).(*image.RGBA)
	cp := image.NewRGBA(image.Rect(0, 0, 30, 32))
	for y := 0; y < 32; y++ {
		for x := 0; x < 30; x++ {
			cp.Set(x, y, sub.At(10+x, 12+y))
		}
	}
	a, err := Upscale(sub, 45, 48, nil)
	if err != nil {
		t.Fatal(err)
	}
	b, _ := Upscale(cp, 45, 48, nil)
	if string(a.Pix) != string(b.Pix) {
		t.Fatal("a sub-image must scale like its copy")
	}
}

func TestAlpha(t *testing.T) {
	src := image.NewNRGBA(image.Rect(0, 0, 8, 8))
	for y := 0; y < 8; y++ {
		for x := 0; x < 8; x++ {
			src.SetNRGBA(x, y, color.NRGBA{200, 100, 50, uint8(x * 36)})
		}
	}
	out, err := Upscale(src, 16, 16, nil)
	if err != nil {
		t.Fatal(err)
	}
	if out.Opaque() {
		t.Fatal("alpha lost")
	}
	if a := out.Pix[3]; a != 0 {
		t.Fatalf("left alpha %d", a)
	}
	for i := 0; i < len(out.Pix); i += 4 {
		if out.Pix[i] > out.Pix[i+3] {
			t.Fatalf("not premultiplied at %d: %v", i/4, out.Pix[i:i+4])
		}
	}
}

func TestLimits(t *testing.T) {
	src := image.NewGray(image.Rect(0, 0, 10, 10))
	cases := []struct{ w, h int }{
		{0, 10}, {10, -1}, {9, 10}, {10, 9}, {41, 40}, {1<<31 - 1, 10}, {1 << 30, 1 << 30}, {1 << 16, 10},
	}
	for _, c := range cases {
		// Fatal, and the small cases first: once a size check is gone, the
		// cases after it would really allocate what they ask for.
		if _, err := Upscale(src, c.w, c.h, nil); !errors.Is(err, ErrSize) {
			t.Fatalf("%dx%d: err = %v", c.w, c.h, err)
		}
	}
	if _, err := Upscale(nil, 20, 20, nil); !errors.Is(err, ErrNilImage) {
		t.Error("nil image accepted")
	}
	if _, err := Upscale(src, 20, 20, &Options{Sharpness: 1000}); !errors.Is(err, ErrSharp) {
		t.Error("absurd sharpness accepted")
	}
	// A huge claimed source is refused before any allocation.
	huge := &image.Gray{Rect: image.Rect(0, 0, 1<<20, 1<<20)}
	if _, err := Upscale(huge, 1<<20, 1<<20, nil); !errors.Is(err, ErrSize) {
		t.Errorf("huge: %v", err)
	}
}

func FuzzUpscale(f *testing.F) {
	f.Add([]byte{1, 2, 3, 4, 5, 6, 7, 8, 9, 10, 11, 12}, uint8(3), uint8(2), uint8(5), uint8(3), int8(0))
	f.Add([]byte{0, 0, 0, 255, 255, 255}, uint8(1), uint8(1), uint8(1), uint8(1), int8(-1))
	f.Fuzz(func(t *testing.T, pix []byte, sw, sh, ow, oh uint8, sharp int8) {
		w, h := int(sw)%40+1, int(sh)%40+1
		m := image.NewRGBA(image.Rect(0, 0, w, h))
		for i := range m.Pix {
			if len(pix) > 0 {
				m.Pix[i] = pix[i%len(pix)]
			}
		}
		out, err := Upscale(m, int(ow)%160+1, int(oh)%160+1, &Options{Sharpness: float32(sharp) / 8})
		if err != nil {
			return
		}
		if out.Bounds().Dx() < w || out.Bounds().Dy() < h {
			t.Fatal("output smaller than input")
		}
	})
}
