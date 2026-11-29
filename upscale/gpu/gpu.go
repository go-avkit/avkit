// Package gpu runs FSR 1.0 (EASU followed by RCAS, as package upscale does on
// the CPU) on the graphics processor: Metal on macOS (go-macos/metal) and
// Vulkan on Linux (go-gfx/vulkan). It is a separate module because the root
// module's CI runners have no GPU.
//
// The arithmetic is that of upscale in 32-bit float, FSR's bit-trick rcp and
// rsqrt included. The result is held to upscale.ErrorBound of the float64
// oracle (upscale/fsrref) by the tests, on the float result before 8-bit
// quantisation, which a test can read back (the bytes alone could only be
// held to half a level, 2e-3).
//
// Sources must be opaque: an image with transparent pixels is refused with
// ErrAlpha. The limits are those of upscale.Upscale.
package gpu

import (
	"errors"
	"fmt"
	"image"
	"image/color"
	"math"
	"unsafe"

	"github.com/go-avkit/avkit/upscale"
	"github.com/go-avkit/avkit/upscale/fsrref"
)

// ErrUnsupported is returned (wrapped) by Open when no GPU backend can run:
// the platform has none, or the machine has no device.
var ErrUnsupported = errors.New("gpu: no GPU backend available")

// ErrAlpha is returned for a source with transparent pixels.
var ErrAlpha = errors.New("gpu: sources with an alpha channel are not supported")

// ErrClosed is returned by a Scaler after Close.
var ErrClosed = errors.New("gpu: scaler closed")

// params is the constant block of both kernels (48 bytes, the same layout in
// MSL and in WGSL).
type params struct {
	SW, SH, OW, OH uint32
	SX, OX, SY, OY float32 // sample position of output i: i*S + O
	K              float32 // RCAS scale, 2^-sharpness
	RCAS, Mode     uint32  // Mode 0: packed RGBA8; 1: four float32 per pixel
	_              uint32
}

// backend is one GPU API.
type backend interface {
	name() string
	// setup allocates the buffers of a geometry. Output is sized for mode.
	setup(sw, sh, ow, oh int, floatOut bool) error
	// src is the packed RGBA8 source (sw*sh*4 bytes) to fill.
	src() []byte
	// run executes both kernels and waits.
	run(p *params) error
	// out is the result of the last run.
	out() []byte
	close()
}

// Scaler upscales frame after frame on the GPU, keeping its buffers between
// frames of the same geometry. It is for one goroutine at a time.
type Scaler struct {
	opt      upscale.Options
	b        backend
	sw, sh   int
	ow, oh   int
	floatOut bool
	set      bool
	closed   bool
}

// Open returns a Scaler with upscale.DefaultOptions on the platform's GPU
// backend. It returns an error wrapping ErrUnsupported when there is none.
func Open() (*Scaler, error) { return OpenOptions(nil) }

// OpenOptions is Open with the given options (nil means the defaults).
// Options.Workers is ignored.
func OpenOptions(opt *upscale.Options) (*Scaler, error) {
	if opt == nil {
		opt = upscale.DefaultOptions()
	}
	if opt.Sharpness != opt.Sharpness || opt.Sharpness > 64 {
		return nil, upscale.ErrSharp
	}
	b, err := openBackendFn()
	if err != nil {
		return nil, err
	}
	return newScaler(b, opt), nil
}

func newScaler(b backend, opt *upscale.Options) *Scaler { return &Scaler{opt: *opt, b: b} }

// Backend names the API in use ("metal" or "vulkan") and the device.
func (s *Scaler) Backend() string { return s.b.name() }

// Close releases the GPU resources. It is safe to call twice.
func (s *Scaler) Close() {
	if s.closed {
		return
	}
	s.closed = true
	s.b.close()
}

func checkSizes(sw, sh, ow, oh int) error {
	if sw <= 0 || sh <= 0 || ow <= 0 || oh <= 0 {
		return fmt.Errorf("%w: %dx%d -> %dx%d", upscale.ErrSize, sw, sh, ow, oh)
	}
	if sw > upscale.MaxDimension || sh > upscale.MaxDimension || ow > upscale.MaxDimension || oh > upscale.MaxDimension {
		return fmt.Errorf("%w: dimension above %d", upscale.ErrSize, upscale.MaxDimension)
	}
	if int64(sw)*int64(sh) > upscale.MaxSourcePixels || int64(ow)*int64(oh) > upscale.MaxOutputPixels {
		return fmt.Errorf("%w: too many pixels", upscale.ErrSize)
	}
	if ow < sw || oh < sh {
		return fmt.Errorf("%w: %dx%d -> %dx%d would downscale", upscale.ErrSize, sw, sh, ow, oh)
	}
	if int64(ow) > int64(sw)*upscale.MaxScale || int64(oh) > int64(sh)*upscale.MaxScale {
		return fmt.Errorf("%w: scale above %dx", upscale.ErrSize, upscale.MaxScale)
	}
	return nil
}

// opaque reports whether src has no transparent pixel; an image type that
// cannot say is taken as not.
func opaque(src image.Image) bool {
	o, ok := src.(interface{ Opaque() bool })
	return ok && o.Opaque()
}

// Upscale scales src to the size of dst and writes the result into dst, with
// the semantics of upscale.Scaler.Upscale. dst must not share memory with src.
func (s *Scaler) Upscale(dst *image.RGBA, src image.Image) error {
	if s.closed {
		return ErrClosed
	}
	if src == nil || dst == nil {
		return upscale.ErrNilImage
	}
	if err := s.prepare(dst.Rect.Dx(), dst.Rect.Dy(), src, false); err != nil {
		return err
	}
	out := s.b.out()
	w := 4 * s.ow
	for y := 0; y < s.oh; y++ {
		o := dst.PixOffset(dst.Rect.Min.X, dst.Rect.Min.Y+y)
		copy(dst.Pix[o:o+w], out[y*w:(y+1)*w])
	}
	return nil
}

// prepare converts src into the backend's buffer and runs the kernels; with
// floatOut the result is four float32 per pixel instead of RGBA8.
func (s *Scaler) prepare(ow, oh int, src image.Image, floatOut bool) error {
	sb := src.Bounds()
	sw, sh := sb.Dx(), sb.Dy()
	if err := checkSizes(sw, sh, ow, oh); err != nil {
		return err
	}
	if !opaque(src) {
		return ErrAlpha
	}
	if !s.set || s.sw != sw || s.sh != sh || s.ow != ow || s.oh != oh || s.floatOut != floatOut {
		if err := s.b.setup(sw, sh, ow, oh, floatOut); err != nil {
			s.set = false
			return err
		}
		s.sw, s.sh, s.ow, s.oh, s.floatOut, s.set = sw, sh, ow, oh, floatOut, true
	}
	pack(s.b.src(), src, sw, sh)
	p := s.params(sw, sh, ow, oh, floatOut)
	return s.b.run(&p)
}

// params is the constant block of a frame of this geometry.
func (s *Scaler) params(sw, sh, ow, oh int, floatOut bool) params {
	p := params{SW: uint32(sw), SH: uint32(sh), OW: uint32(ow), OH: uint32(oh), K: 1}
	p.SX, p.OX = axis(sw, ow)
	p.SY, p.OY = axis(sh, oh)
	if s.opt.Sharpness >= 0 {
		p.RCAS = 1
		p.K = float32(math.Exp2(float64(-s.opt.Sharpness)))
	}
	if floatOut {
		p.Mode = 1
	}
	return p
}

// phaseTable is the source position of every output column then every output
// row, as float32 pairs (floor, fraction), from fsrref.Phase: exact in
// integers on the host, because computed in floats the position is an exact
// integer for odd:odd reduced ratios and the floor is then decided by rounding.
// Column x is at pair x, row y at pair ow+y.
func phaseTable(sw, sh, ow, oh int) []float32 {
	t := make([]float32, 0, 2*(ow+oh))
	for _, a := range [2][2]int{{sw, ow}, {sh, oh}} {
		for i := 0; i < a[1]; i++ {
			f, num, den := fsrref.Phase(a[0], a[1], i)
			t = append(t, float32(f), float32(float64(num)/float64(den)))
		}
	}
	return t
}

// axis is FsrEasuCon for one axis: output sample i is at i*scale+off. The
// kernels no longer read it (phaseTable replaced it); it stays in params.
func axis(in, out int) (scale, off float32) {
	rcp := float32(1) / float32(out)
	scale = float32(in) * rcp
	off = 0.5*float32(in)*rcp - 0.5
	return
}

// pack writes src as RGBA8 words, with the 8-bit conversions of package
// upscale (the JFIF integer arithmetic of image/color for YCbCr).
func pack(d []byte, src image.Image, w, h int) {
	b := src.Bounds()
	switch m := src.(type) {
	case *image.YCbCr:
		sx := 0
		switch m.SubsampleRatio {
		case image.YCbCrSubsampleRatio422, image.YCbCrSubsampleRatio420:
			sx = 1
		case image.YCbCrSubsampleRatio411, image.YCbCrSubsampleRatio410:
			sx = 2
		}
		for y := 0; y < h; y++ {
			yy := b.Min.Y + y
			yr := m.Y[m.YOffset(b.Min.X, yy):][:w]
			co := m.COffset(b.Min.X, yy)
			cb, cr := m.Cb[co:], m.Cr[co:]
			row := d[4*y*w : 4*(y+1)*w]
			c0 := b.Min.X >> sx
			for x, yv := range yr {
				ci := (b.Min.X+x)>>sx - c0
				r, g, bl := ycc(yv, cb[ci], cr[ci])
				row[4*x], row[4*x+1], row[4*x+2], row[4*x+3] = r, g, bl, 255
			}
		}
	case *image.RGBA:
		for y := 0; y < h; y++ {
			s := m.Pix[m.PixOffset(b.Min.X, b.Min.Y+y):]
			row := d[4*y*w : 4*(y+1)*w]
			for x := 0; x < w; x++ {
				row[4*x], row[4*x+1], row[4*x+2], row[4*x+3] = s[4*x], s[4*x+1], s[4*x+2], 255
			}
		}
	case *image.NRGBA:
		for y := 0; y < h; y++ {
			s := m.Pix[m.PixOffset(b.Min.X, b.Min.Y+y):]
			row := d[4*y*w : 4*(y+1)*w]
			for x := 0; x < w; x++ {
				row[4*x], row[4*x+1], row[4*x+2], row[4*x+3] = s[4*x], s[4*x+1], s[4*x+2], 255
			}
		}
	case *image.Gray:
		for y := 0; y < h; y++ {
			s := m.Pix[m.PixOffset(b.Min.X, b.Min.Y+y):]
			row := d[4*y*w : 4*(y+1)*w]
			for x := 0; x < w; x++ {
				row[4*x], row[4*x+1], row[4*x+2], row[4*x+3] = s[x], s[x], s[x], 255
			}
		}
	default:
		for y := 0; y < h; y++ {
			row := d[4*y*w : 4*(y+1)*w]
			for x := 0; x < w; x++ {
				c := color.NRGBAModel.Convert(src.At(b.Min.X+x, b.Min.Y+y)).(color.NRGBA)
				row[4*x], row[4*x+1], row[4*x+2], row[4*x+3] = c.R, c.G, c.B, 255
			}
		}
	}
}

// ycc is color.YCbCrToRGB (same integer arithmetic).
func ycc(y, cb, cr uint8) (r, g, b uint8) {
	yy1 := int32(y) * 0x10101
	cb1, cr1 := int32(cb)-128, int32(cr)-128
	return clip8(yy1 + 91881*cr1), clip8(yy1 - 22554*cb1 - 46802*cr1), clip8(yy1 + 116130*cb1)
}

func clip8(v int32) uint8 {
	if uint32(v)&0xff000000 == 0 {
		return uint8(v >> 16)
	}
	return uint8(^(v >> 31))
}

// paramBytes views p as its 48 bytes.
func paramBytes(p *params) []byte {
	return unsafe.Slice((*byte)(unsafe.Pointer(p)), unsafe.Sizeof(*p))
}

// floatBytes views f as its bytes.
func floatBytes(f []float32) []byte {
	return unsafe.Slice((*byte)(unsafe.Pointer(unsafe.SliceData(f))), 4*len(f))
}

// floatsOf views b (four-byte aligned) as float32s.
func floatsOf(b []byte) []float32 {
	return unsafe.Slice((*float32)(unsafe.Pointer(unsafe.SliceData(b))), len(b)/4)
}
