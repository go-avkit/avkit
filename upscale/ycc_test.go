package upscale

import (
	"image"
	"image/color"
	"testing"
)

// TestYccIsStdlib checks the inlined conversion against color.YCbCrToRGB on
// every input.
func TestYccIsStdlib(t *testing.T) {
	for y := 0; y < 256; y++ {
		for cb := 0; cb < 256; cb++ {
			for cr := 0; cr < 256; cr++ {
				r, g, b := ycc(uint8(y), uint8(cb), uint8(cr))
				wr, wg, wb := color.YCbCrToRGB(uint8(y), uint8(cb), uint8(cr))
				if r != wr || g != wg || b != wb {
					t.Fatalf("ycc(%d,%d,%d) = %d,%d,%d, want %d,%d,%d", y, cb, cr, r, g, b, wr, wg, wb)
				}
			}
		}
	}
}

// TestFromYCbCrAllRatios compares the planar conversion of every subsampling
// ratio, on a sub-image with an odd origin, with the colour model's At().
func TestFromYCbCrAllRatios(t *testing.T) {
	for _, ratio := range []image.YCbCrSubsampleRatio{
		image.YCbCrSubsampleRatio444, image.YCbCrSubsampleRatio422, image.YCbCrSubsampleRatio420,
		image.YCbCrSubsampleRatio440, image.YCbCrSubsampleRatio411, image.YCbCrSubsampleRatio410,
	} {
		full := image.NewYCbCr(image.Rect(0, 0, 23, 19), ratio)
		for i := range full.Y {
			full.Y[i] = uint8(i * 7)
		}
		for i := range full.Cb {
			full.Cb[i], full.Cr[i] = uint8(i*13), uint8(255-i*5)
		}
		for _, src := range []*image.YCbCr{full, full.SubImage(image.Rect(3, 5, 18, 14)).(*image.YCbCr)} {
			p := fromImage(src)
			b := src.Bounds()
			for y := 0; y < b.Dy(); y++ {
				for x := 0; x < b.Dx(); x++ {
					c := color.RGBAModel.Convert(src.At(b.Min.X+x, b.Min.Y+y)).(color.RGBA)
					i := p.at(x, y)
					if p.r[i] != lut8[c.R] || p.g[i] != lut8[c.G] || p.b[i] != lut8[c.B] {
						t.Fatalf("ratio %v (%d,%d): planar %v,%v,%v, At %v", ratio, x, y, p.r[i], p.g[i], p.b[i], c)
					}
				}
			}
		}
	}
}
