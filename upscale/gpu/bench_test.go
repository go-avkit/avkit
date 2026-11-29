package gpu

import (
	"image"
	"testing"

	"github.com/go-avkit/avkit/upscale"
)

// benchSrc is upscale's benchmark source: 4:2:0 YCbCr.
func benchSrc(w, h int) *image.YCbCr {
	m := image.NewYCbCr(image.Rect(0, 0, w, h), image.YCbCrSubsampleRatio420)
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			m.Y[y*m.YStride+x] = uint8(x*3 + y*5 + (x*y)>>6)
		}
	}
	for i := range m.Cb {
		m.Cb[i], m.Cr[i] = uint8(i), uint8(255-i)
	}
	return m
}

// BenchmarkGPU720to1080 is a 1280x720 YCbCr 4:2:0 frame to 1920x1080 RGBA at
// sharpness 0.2, on the GPU. "frame" is everything Upscale does (conversion
// and upload, both kernels, readback into dst); "dispatch" is the two kernels
// and the wait alone, on a frame already uploaded.
func BenchmarkGPU720to1080(b *testing.B) {
	s := openOrSkip(b, &upscale.Options{Sharpness: 0.2})
	defer s.Close()
	src := benchSrc(1280, 720)
	dst := image.NewRGBA(image.Rect(0, 0, 1920, 1080))
	if err := s.Upscale(dst, src); err != nil { // the first frame allocates
		b.Fatal(err)
	}
	b.Run("frame", func(b *testing.B) {
		b.SetBytes(1920 * 1080)
		for b.Loop() {
			if err := s.Upscale(dst, src); err != nil {
				b.Fatal(err)
			}
		}
	})
	b.Run("dispatch", func(b *testing.B) {
		p := s.params(1280, 720, 1920, 1080, false)
		b.SetBytes(1920 * 1080)
		for b.Loop() {
			if err := s.b.run(&p); err != nil {
				b.Fatal(err)
			}
		}
	})
}
