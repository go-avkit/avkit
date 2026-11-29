package upscale

import (
	"image"
	"image/color"
	"testing"
)

// bare hides every optional method of the wrapped image, forcing the
// generic path through the colour model.
type bare struct{ m image.Image }

func (b bare) ColorModel() color.Model { return b.m.ColorModel() }
func (b bare) Bounds() image.Rectangle { return b.m.Bounds() }
func (b bare) At(x, y int) color.Color { return b.m.At(x, y) }

func near(a, b uint8) bool { return a == b || a+1 == b || b+1 == a }

// flatCase upscales a flat 6x6 image of colour c and expects every output
// pixel to be want (RGBA, premultiplied) within one level.
func flatCase(t *testing.T, name string, src image.Image, want color.RGBA) {
	t.Helper()
	got, err := Upscale(src, 12, 12, &Options{Sharpness: -1})
	if err != nil {
		t.Fatalf("%s: %v", name, err)
	}
	for i := 0; i < len(got.Pix); i += 4 {
		g := color.RGBA{got.Pix[i], got.Pix[i+1], got.Pix[i+2], got.Pix[i+3]}
		if !near(g.R, want.R) || !near(g.G, want.G) || !near(g.B, want.B) || g.A != want.A {
			t.Fatalf("%s: pixel %d = %v, want %v", name, i/4, g, want)
		}
	}
}

func TestInputTypes(t *testing.T) {
	r := image.Rect(0, 0, 6, 6)

	nrgba := image.NewNRGBA(r)
	for y := 0; y < 6; y++ {
		for x := 0; x < 6; x++ {
			nrgba.SetNRGBA(x, y, color.NRGBA{100, 150, 200, 255})
		}
	}
	flatCase(t, "NRGBA opaque", nrgba, color.RGBA{100, 150, 200, 255})

	half := image.NewNRGBA(r)
	for y := 0; y < 6; y++ {
		for x := 0; x < 6; x++ {
			half.SetNRGBA(x, y, color.NRGBA{100, 150, 200, 128})
		}
	}
	// premultiplied by 128/255
	flatCase(t, "NRGBA alpha", half, color.RGBA{50, 75, 100, 128})

	gray := image.NewGray(r)
	for i := range gray.Pix {
		gray.Pix[i] = 77
	}
	flatCase(t, "Gray", gray, color.RGBA{77, 77, 77, 255})

	pal := image.NewPaletted(r, color.Palette{color.RGBA{10, 20, 30, 255}})
	flatCase(t, "Paletted opaque (generic, Opaque method)", pal, color.RGBA{10, 20, 30, 255})

	flatCase(t, "bare opaque colour (generic, no Opaque method)", bare{nrgba}, color.RGBA{100, 150, 200, 255})
	flatCase(t, "bare alpha (generic, no Opaque method)", bare{half}, color.RGBA{50, 75, 100, 128})

	tr := image.NewPaletted(r, color.Palette{color.NRGBA{100, 150, 200, 128}})
	flatCase(t, "Paletted translucent (generic, Opaque false)", tr, color.RGBA{50, 75, 100, 128})
}
