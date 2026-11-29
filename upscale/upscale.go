// Package upscale is a pure-Go port of AMD FidelityFX Super Resolution 1.0
// (FSR 1): EASU, an edge-adaptive spatial upsampler, followed by RCAS, a
// robust contrast-adaptive sharpener. It is meant for playback-time
// upscaling of decoded video frames (an *image.YCbCr from an avkit decoder)
// and of still images, at any scale from 1x to 4x per axis (FSR's design
// range is 1x to 2x).
//
// The arithmetic follows ffx_fsr1.h in its 32-bit float mode, including
// FSR's own approximations of rcp and rsqrt (APrxLoRcpF1, APrxLoRsqF1,
// APrxMedRcpF1). Edges are clamped. The reference is
// https://github.com/GPUOpen-Effects/FidelityFX-FSR (MIT licence, copyright
// (c) 2021 Advanced Micro Devices, Inc.; the notice is in LICENSE-FSR1.txt).
//
// Accuracy contract: against a float64 transliteration of the reference
// (the oracle in the tests, which applies the same bit-level approximations)
// the float32 pipeline stays within ErrorBound of the exact result, on a
// 0..1 colour scale, except for the measure-zero set of pixels where a
// comparison in the reference (a clamp, a min/max, the "direction is zero"
// test) flips under rounding; those are bounded by the local colour range.
// FSR operates on gamma-encoded RGB; no colour-space conversion is done
// other than the JFIF YCbCr to RGB conversion of the Go standard library.
package upscale

import (
	"errors"
	"fmt"
	"image"
	"image/color"
)

// ErrorBound is the maximum absolute difference, on a 0..1 colour scale,
// between this package and the float64 oracle asserted by the test suite.
//
// The bound is 2e-4 because the compiler may contract multiplies and adds
// into FMAs (always on arm64, with GOEXPERIMENT=simd on amd64); at the
// maximum RCAS sharpness that moves a few samples by up to 1.1e-4, measured
// in CI. Without contraction the worst error is 2.7e-5.
const ErrorBound = 2e-4

// Hard limits, checked before any allocation. They keep every size
// computation inside 32 bits of headroom and bound memory to a few hundred
// megabytes at the limit.
const (
	MaxSourcePixels = 1 << 25 // 33.5 Mpx (8192 x 4096)
	MaxOutputPixels = 1 << 27 // 134 Mpx (16384 x 8192)
	MaxDimension    = 1 << 15
	MaxScale        = 4
)

// Errors returned by Upscale.
var (
	ErrNilImage = errors.New("upscale: nil image")
	ErrSize     = errors.New("upscale: invalid size")
	ErrSharp    = errors.New("upscale: invalid sharpness")
)

// Options configures Upscale.
type Options struct {
	// Sharpness is the RCAS attenuation in stops: 0 is the maximum
	// sharpness, each +1 halves it. A negative value disables RCAS. FSR
	// integrations commonly use 0.2.
	Sharpness float32
}

// DefaultOptions returns RCAS enabled at 0.2 stops of attenuation.
func DefaultOptions() *Options { return &Options{Sharpness: 0.2} }

// padding of the clamped source planes: EASU reads x-1..x+2 and y-1..y+2
// around the integer position of its "f" tap, which may be -1.
const (
	padLo = 2
	padHi = 3
)

// planes is the source as edge-padded planar float32, plus the FSR luma
// (twice the usual, as in the reference) so that it is computed once per
// source pixel instead of once per tap.
type planes struct {
	w, h, stride int
	r, g, b, l   []float32
	a            []float32 // nil when the image is opaque
	tapOff       [12]int   // buffer offsets of the 12 EASU taps from "f"
}

func (p *planes) at(x, y int) int { return (y+padLo)*p.stride + x + padLo }

func checkSizes(sw, sh, ow, oh int) error {
	if sw <= 0 || sh <= 0 || ow <= 0 || oh <= 0 {
		return fmt.Errorf("%w: %dx%d -> %dx%d", ErrSize, sw, sh, ow, oh)
	}
	if sw > MaxDimension || sh > MaxDimension || ow > MaxDimension || oh > MaxDimension {
		return fmt.Errorf("%w: dimension above %d", ErrSize, MaxDimension)
	}
	if int64(sw)*int64(sh) > MaxSourcePixels || int64(ow)*int64(oh) > MaxOutputPixels {
		return fmt.Errorf("%w: too many pixels", ErrSize)
	}
	if ow < sw || oh < sh {
		return fmt.Errorf("%w: %dx%d -> %dx%d would downscale", ErrSize, sw, sh, ow, oh)
	}
	if int64(ow) > int64(sw)*MaxScale || int64(oh) > int64(sh)*MaxScale {
		return fmt.Errorf("%w: scale above %dx", ErrSize, MaxScale)
	}
	return nil
}

var lut8 = func() (t [256]float32) {
	for i := range t {
		t[i] = float32(i) / 255
	}
	return
}()

// vecSlack is at least the widest vector length in floats (AVX-512: 16).
const vecSlack = 64

func newPlanes(w, h int, alpha bool) *planes {
	p := &planes{w: w, h: h, stride: w + padLo + padHi}
	n := p.stride * (h + padLo + padHi)
	// Each colour plane keeps vecSlack spare floats past its end (in its
	// capacity, reached by reslicing to cap), so that a vector load starting on
	// the last pixels stays inside the buffer.
	m := n + vecSlack
	buf := make([]float32, 4*m)
	p.r, p.g, p.b, p.l = buf[:n:m], buf[m:m+n:2*m], buf[2*m:2*m+n:3*m], buf[3*m:3*m+n:4*m]
	for k := range p.tapOff {
		p.tapOff[k] = int(tapDY[k])*p.stride + int(tapDX[k])
	}
	if alpha {
		p.a = make([]float32, n)
	}
	return p
}

// finish computes luma and replicates the borders (clamp to edge).
func (p *planes) finish() {
	pl := [][]float32{p.r, p.g, p.b, p.l}
	if p.a != nil {
		pl = append(pl, p.a)
	}
	for y := 0; y < p.h; y++ {
		o := p.at(0, y)
		for x := 0; x < p.w; x++ {
			i := o + x
			p.l[i] = p.b[i]*0.5 + (p.r[i]*0.5 + p.g[i])
		}
	}
	for _, s := range pl {
		for y := 0; y < p.h; y++ {
			o := p.at(0, y)
			for i := 1; i <= padLo; i++ {
				s[o-i] = s[o]
			}
			for i := 0; i < padHi; i++ {
				s[o+p.w+i] = s[o+p.w-1]
			}
		}
		row := p.at(-padLo, 0)
		for i := 1; i <= padLo; i++ {
			copy(s[row-i*p.stride:row-i*p.stride+p.stride], s[row:row+p.stride])
		}
		last := p.at(-padLo, p.h-1)
		for i := 1; i <= padHi; i++ {
			copy(s[last+i*p.stride:last+i*p.stride+p.stride], s[last:last+p.stride])
		}
	}
}

// fromImage converts src to planes. Opaque images take no alpha plane.
func fromImage(src image.Image) *planes {
	b := src.Bounds()
	w, h := b.Dx(), b.Dy()
	switch m := src.(type) {
	case *image.YCbCr:
		p := newPlanes(w, h, false)
		sx := 0 // horizontal chroma subsampling shift
		switch m.SubsampleRatio {
		case image.YCbCrSubsampleRatio422, image.YCbCrSubsampleRatio420:
			sx = 1
		case image.YCbCrSubsampleRatio411, image.YCbCrSubsampleRatio410:
			sx = 2
		}
		for y := 0; y < h; y++ {
			o := p.at(0, y)
			yy := b.Min.Y + y
			yr := m.Y[m.YOffset(b.Min.X, yy):][:w]
			co, c0 := m.COffset(b.Min.X, yy), b.Min.X>>sx
			cb, cr := m.Cb[co:], m.Cr[co:]
			pr, pg, pb := p.r[o:o+w], p.g[o:o+w], p.b[o:o+w]
			for x, yv := range yr {
				ci := (b.Min.X+x)>>sx - c0
				r, g, bl := ycc(yv, cb[ci], cr[ci])
				pr[x], pg[x], pb[x] = lut8[r], lut8[g], lut8[bl]
			}
		}
		p.finish()
		return p
	case *image.RGBA:
		return fromRGBA(m, w, h, b)
	case *image.NRGBA:
		opaque := m.Opaque()
		p := newPlanes(w, h, !opaque)
		for y := 0; y < h; y++ {
			o := p.at(0, y)
			s := m.Pix[m.PixOffset(b.Min.X, b.Min.Y+y):]
			for x := 0; x < w; x++ {
				p.r[o+x], p.g[o+x], p.b[o+x] = lut8[s[4*x]], lut8[s[4*x+1]], lut8[s[4*x+2]]
				if !opaque {
					p.a[o+x] = lut8[s[4*x+3]]
				}
			}
		}
		p.finish()
		return p
	case *image.Gray:
		p := newPlanes(w, h, false)
		for y := 0; y < h; y++ {
			o := p.at(0, y)
			s := m.Pix[m.PixOffset(b.Min.X, b.Min.Y+y):]
			for x := 0; x < w; x++ {
				v := lut8[s[x]]
				p.r[o+x], p.g[o+x], p.b[o+x] = v, v, v
			}
		}
		p.finish()
		return p
	}
	// Generic path through the colour model (slow, any image.Image).
	opaque := true
	if o, ok := src.(interface{ Opaque() bool }); ok {
		opaque = o.Opaque()
	} else {
		opaque = false
	}
	p := newPlanes(w, h, !opaque)
	for y := 0; y < h; y++ {
		o := p.at(0, y)
		for x := 0; x < w; x++ {
			c := color.NRGBAModel.Convert(src.At(b.Min.X+x, b.Min.Y+y)).(color.NRGBA)
			p.r[o+x], p.g[o+x], p.b[o+x] = lut8[c.R], lut8[c.G], lut8[c.B]
			if !opaque {
				p.a[o+x] = lut8[c.A]
			}
		}
	}
	p.finish()
	return p
}

// ycc is color.YCbCrToRGB (same integer arithmetic), small enough to inline.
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

func fromRGBA(m *image.RGBA, w, h int, b image.Rectangle) *planes {
	opaque := m.Opaque()
	p := newPlanes(w, h, !opaque)
	for y := 0; y < h; y++ {
		o := p.at(0, y)
		s := m.Pix[m.PixOffset(b.Min.X, b.Min.Y+y):]
		for x := 0; x < w; x++ {
			r, g, bl, a := s[4*x], s[4*x+1], s[4*x+2], s[4*x+3]
			if opaque || a == 255 {
				p.r[o+x], p.g[o+x], p.b[o+x] = lut8[r], lut8[g], lut8[bl]
			} else if a > 0 { // un-premultiply
				f := 1 / float32(a)
				p.r[o+x], p.g[o+x], p.b[o+x] = min(float32(r)*f, 1), min(float32(g)*f, 1), min(float32(bl)*f, 1)
			}
			if !opaque {
				p.a[o+x] = lut8[a]
			}
		}
	}
	p.finish()
	return p
}

// Upscale scales src to w x h (each at least the source size and at most
// MaxScale times it) with EASU, then sharpens with RCAS unless
// opt.Sharpness < 0. A nil opt means DefaultOptions. The result is an
// *image.RGBA with origin (0, 0); it is opaque when src is.
func Upscale(src image.Image, w, h int, opt *Options) (*image.RGBA, error) {
	if src == nil {
		return nil, ErrNilImage
	}
	if opt == nil {
		opt = DefaultOptions()
	}
	sb := src.Bounds()
	if err := checkSizes(sb.Dx(), sb.Dy(), w, h); err != nil {
		return nil, err
	}
	if opt.Sharpness != opt.Sharpness || opt.Sharpness > 64 {
		return nil, ErrSharp
	}
	p := fromImage(src)
	dst := image.NewRGBA(image.Rect(0, 0, w, h))
	run(p, w, h, opt.Sharpness, func(y int, r, g, b, a []float32) {
		o := dst.PixOffset(0, y)
		d := dst.Pix[o : o+4*w : o+4*w]
		if a == nil {
			packOpaqueFn(d, r[:w], g[:w], b[:w])
			return
		}
		for x := 0; x < w; x++ {
			al := q8(a[x])
			f := float32(al) * (1.0 / 255)
			d[4*x], d[4*x+1], d[4*x+2], d[4*x+3] = q8(r[x]*f), q8(g[x]*f), q8(b[x]*f), al
		}
	})
	return dst, nil
}

// packOpaqueFn converts one row of opaque float pixels to RGBA bytes: the
// scalar loop here, replaced by the vector one at init under GOEXPERIMENT=simd.
var packOpaqueFn = packOpaque

func packOpaque(d []byte, r, g, b []float32) {
	for x := range r {
		d[4*x], d[4*x+1], d[4*x+2], d[4*x+3] = q8(r[x]), q8(g[x]), q8(b[x]), 255
	}
}

// q8 quantises a 0..1 value to 8 bits with round-to-nearest.
func q8(v float32) uint8 {
	// max/min of the builtin are NaN-propagating, so test NaN first via
	// the comparison form: !(v > 0) is true for NaN.
	if !(v > 0) {
		return 0
	}
	return uint8(min(v*255+0.5, 255))
}
