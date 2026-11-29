package upscale

import (
	"fmt"
	"image"
	"testing"
)

// BenchmarkScaler720to1080 is the video case: one Scaler, frame after frame,
// on a fixed number of workers. It reports no allocation.
func BenchmarkScaler720to1080(b *testing.B) {
	for _, workers := range []int{1, 2, 4, 8, 16} {
		b.Run(fmt.Sprintf("workers=%d", workers), func(b *testing.B) {
			src := benchSrc(1280, 720)
			dst := image.NewRGBA(image.Rect(0, 0, 1920, 1080))
			s := NewScaler(&Options{Sharpness: 0.2, Workers: workers})
			if err := s.Upscale(dst, src); err != nil { // the first frame allocates
				b.Fatal(err)
			}
			b.SetBytes(1920 * 1080)
			b.ReportAllocs()
			for b.Loop() {
				if err := s.Upscale(dst, src); err != nil {
					b.Fatal(err)
				}
			}
		})
	}
}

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

func benchUpscale(b *testing.B, sw, sh, ow, oh int, o *Options) {
	src := benchSrc(sw, sh)
	b.SetBytes(int64(ow * oh))
	b.ReportAllocs()
	for b.Loop() {
		if _, err := Upscale(src, ow, oh, o); err != nil {
			b.Fatal(err)
		}
	}
}

func Benchmark720to1080(b *testing.B) { benchUpscale(b, 1280, 720, 1920, 1080, nil) }
func Benchmark720to1080EASU(b *testing.B) {
	benchUpscale(b, 1280, 720, 1920, 1080, &Options{Sharpness: -1})
}
func Benchmark1080to2160(b *testing.B) { benchUpscale(b, 1920, 1080, 3840, 2160, nil) }
