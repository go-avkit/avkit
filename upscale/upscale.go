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
// (package fsrref, which applies the same bit-level approximations)
// the float32 pipeline stays within ErrorBound of the exact result, on a
// 0..1 colour scale, on the corpus of TestOracle, and on every sample whose
// edge analysis is well conditioned. It is not a bound on every input: EASU
// measures an edge by |d-b| / max(|d-c|, |c-b|) on the lumas of three
// neighbours, which is 0/0 where different colours share a luma, and the
// reference defines no answer there; each precision answers with its rounding
// noise (the oracle's 7e-9, this package's exact 0 or 6e-8). On noise of at
// most 3 levels of 255, 3.6 % of the samples have such a neighbourhood and
// 0.9 % differ by more than ErrorBound, by up to 4.7e-3 (TestOracleLowContrast;
// since v0.21.0, every path, as in the reference's own float32). There the
// stated bound is ErrorBound plus the range of the four nearest source
// colours, which EASU's final clamp enforces.
// The position of an output pixel in the source is computed in integers, by
// this package and by fsrref alike: in floats it falls on an integer whenever
// the two sizes, reduced, are both odd (640 to 1920), and a float32 and a
// float64 floor then pick different footprints.
// FSR operates on gamma-encoded RGB; no colour-space conversion is done
// other than the JFIF YCbCr to RGB conversion of the Go standard library.
//
// A frame is shared between Options.Workers goroutines as bands of rows.
// Every output row is a function of the source alone, so the result is the
// same for any number of workers, byte for byte. For video, a Scaler keeps
// its buffers between frames and allocates nothing after the first.
package upscale

import (
	"errors"
	"fmt"
	"image"
	"image/color"
	"runtime"
	"sync"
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
// computation inside 32 bits of headroom and bound memory: at the limit,
// about 0.5 GB of source planes, 0.5 GB of output and, per worker, the rows
// counted at MaxWorkers (0.7 GB for 64 workers at the widest output).
const (
	MaxSourcePixels = 1 << 25 // 33.5 Mpx (8192 x 4096)
	MaxOutputPixels = 1 << 27 // 134 Mpx (16384 x 8192)
	MaxDimension    = 1 << 15
	MaxScale        = 4
	// MaxWorkers bounds Options.Workers: each worker owns about 90 rows of
	// output-width floats (11 MB at the widest output), so the count is a
	// memory bound too.
	MaxWorkers = 64
)

// Errors returned by Upscale.
var (
	ErrNilImage = errors.New("upscale: nil image")
	ErrSize     = errors.New("upscale: invalid size")
	ErrSharp    = errors.New("upscale: invalid sharpness")
	ErrDst      = errors.New("upscale: destination buffer does not hold its rectangle")
)

// Options configures Upscale.
type Options struct {
	// Sharpness is the RCAS attenuation in stops: 0 is the maximum
	// sharpness, each +1 halves it. A negative value disables RCAS. FSR
	// integrations commonly use 0.2.
	Sharpness float32
	// Workers is the number of goroutines a frame is shared between, as
	// bands of rows. Zero or less means runtime.GOMAXPROCS(0); values above
	// MaxWorkers, or above the number of output rows, are lowered to it.
	// The output does not depend on it.
	Workers int
}

// DefaultOptions returns RCAS enabled at 0.2 stops of attenuation, on
// GOMAXPROCS workers.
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
	gen          uint32    // counts the pictures loaded: a cache of rows is keyed by it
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

// all lists the planes, alpha last when there is one.
func (p *planes) all() (pl [5][]float32, n int) {
	pl = [5][]float32{p.r, p.g, p.b, p.l, p.a}
	if p.a == nil {
		return pl, 4
	}
	return pl, 5
}

// lumaRowFn computes the FSR luma of one row. Halving is exact, so the vector
// kernel that replaces it under GOEXPERIMENT=simd gives the same bits.
var lumaRowFn = lumaRow

func lumaRow(l, r, g, b []float32) {
	for x := range l {
		l[x] = b[x]*0.5 + (r[x]*0.5 + g[x])
	}
}

// finishRows computes the luma of rows y0..y1-1 and replicates their left
// and right borders (clamp to edge). Rows are independent of one another.
func (p *planes) finishRows(y0, y1 int) {
	pl, n := p.all()
	for y := y0; y < y1; y++ {
		o := p.at(0, y)
		r, g, b, l := p.r[o:o+p.w], p.g[o:o+p.w], p.b[o:o+p.w], p.l[o:o+p.w]
		lumaRowFn(l, r, g, b)
		for _, s := range pl[:n] {
			for i := 1; i <= padLo; i++ {
				s[o-i] = s[o]
			}
			for i := 0; i < padHi; i++ {
				s[o+p.w+i] = s[o+p.w-1]
			}
		}
	}
}

// padRows replicates the first and last rows into the top and bottom
// borders, once every row is finished, and marks the planes as a new picture.
func (p *planes) padRows() {
	pl, n := p.all()
	for _, s := range pl[:n] {
		row := p.at(-padLo, 0)
		for i := 1; i <= padLo; i++ {
			copy(s[row-i*p.stride:row-i*p.stride+p.stride], s[row:row+p.stride])
		}
		last := p.at(-padLo, p.h-1)
		for i := 1; i <= padHi; i++ {
			copy(s[last+i*p.stride:last+i*p.stride+p.stride], s[last:last+p.stride])
		}
	}
	p.gen++
}

// finish completes planes whose colour (and alpha) were written directly.
func (p *planes) finish() {
	p.finishRows(0, p.h)
	p.padRows()
}

// srcKind reports whether src needs an alpha plane, and whether its rows may
// be read by several goroutines at once (the image types of the standard
// library; an arbitrary image.Image is read by one).
func srcKind(src image.Image) (alpha, concurrent bool) {
	switch m := src.(type) {
	case *image.YCbCr, *image.Gray:
		return false, true
	case *image.RGBA:
		return !m.Opaque(), true
	case *image.NRGBA:
		return !m.Opaque(), true
	}
	if o, ok := src.(interface{ Opaque() bool }); ok {
		return !o.Opaque(), false
	}
	return true, false
}

// convert fills rows y0..y1-1 of the planes from src, whose size is theirs,
// and finishes them. Bands of rows may be converted concurrently.
func (p *planes) convert(src image.Image, y0, y1 int) {
	b := src.Bounds()
	w := p.w
	switch m := src.(type) {
	case *image.YCbCr:
		sx := 0 // horizontal chroma subsampling shift
		switch m.SubsampleRatio {
		case image.YCbCrSubsampleRatio422, image.YCbCrSubsampleRatio420:
			sx = 1
		case image.YCbCrSubsampleRatio411, image.YCbCrSubsampleRatio410:
			sx = 2
		}
		for y := y0; y < y1; y++ {
			o := p.at(0, y)
			yy := b.Min.Y + y
			yr := m.Y[m.YOffset(b.Min.X, yy):][:w]
			co := m.COffset(b.Min.X, yy)
			yccRowFn(p.r[o:o+w], p.g[o:o+w], p.b[o:o+w], yr, m.Cb[co:], m.Cr[co:], b.Min.X, sx)
		}
	case *image.RGBA:
		for y := y0; y < y1; y++ {
			o := p.at(0, y)
			s := m.Pix[m.PixOffset(b.Min.X, b.Min.Y+y):]
			for x := 0; x < w; x++ {
				r, g, bl, a := s[4*x], s[4*x+1], s[4*x+2], s[4*x+3]
				switch {
				case p.a == nil || a == 255:
					p.r[o+x], p.g[o+x], p.b[o+x] = lut8[r], lut8[g], lut8[bl]
				case a > 0: // un-premultiply
					f := 1 / float32(a)
					p.r[o+x], p.g[o+x], p.b[o+x] = min(float32(r)*f, 1), min(float32(g)*f, 1), min(float32(bl)*f, 1)
				default: // the planes are reused: a transparent pixel is written too
					p.r[o+x], p.g[o+x], p.b[o+x] = 0, 0, 0
				}
				if p.a != nil {
					p.a[o+x] = lut8[a]
				}
			}
		}
	case *image.NRGBA:
		for y := y0; y < y1; y++ {
			o := p.at(0, y)
			s := m.Pix[m.PixOffset(b.Min.X, b.Min.Y+y):]
			for x := 0; x < w; x++ {
				p.r[o+x], p.g[o+x], p.b[o+x] = lut8[s[4*x]], lut8[s[4*x+1]], lut8[s[4*x+2]]
				if p.a != nil {
					p.a[o+x] = lut8[s[4*x+3]]
				}
			}
		}
	case *image.Gray:
		for y := y0; y < y1; y++ {
			o := p.at(0, y)
			s := m.Pix[m.PixOffset(b.Min.X, b.Min.Y+y):]
			for x := 0; x < w; x++ {
				v := lut8[s[x]]
				p.r[o+x], p.g[o+x], p.b[o+x] = v, v, v
			}
		}
	default:
		// Generic path through the colour model (slow, any image.Image).
		for y := y0; y < y1; y++ {
			o := p.at(0, y)
			for x := 0; x < w; x++ {
				c := color.NRGBAModel.Convert(src.At(b.Min.X+x, b.Min.Y+y)).(color.NRGBA)
				p.r[o+x], p.g[o+x], p.b[o+x] = lut8[c.R], lut8[c.G], lut8[c.B]
				if p.a != nil {
					p.a[o+x] = lut8[c.A]
				}
			}
		}
	}
	p.finishRows(y0, y1)
}

// yccRowFn converts one row of Y'CbCr to planar float RGB. x0 is the image
// column of yr[0] and sx the horizontal chroma shift; cb and cr start at the
// chroma sample of column x0.
var yccRowFn = yccRow

func yccRow(pr, pg, pb []float32, yr, cb, cr []uint8, x0, sx int) {
	c0 := x0 >> sx
	for x, yv := range yr {
		ci := (x0+x)>>sx - c0
		r, g, bl := ycc(yv, cb[ci], cr[ci])
		pr[x], pg[x], pb[x] = lut8[r], lut8[g], lut8[bl]
	}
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

// Upscale scales src to w x h (each at least the source size and at most
// MaxScale times it) with EASU, then sharpens with RCAS unless
// opt.Sharpness < 0. A nil opt means DefaultOptions. The result is an
// *image.RGBA with origin (0, 0); it is opaque when src is.
//
// For a stream of frames, a Scaler does the same without allocating.
func Upscale(src image.Image, w, h int, opt *Options) (*image.RGBA, error) {
	if src == nil {
		return nil, ErrNilImage
	}
	s := NewScaler(opt)
	if err := s.check(src, w, h); err != nil {
		return nil, err
	}
	dst := image.NewRGBA(image.Rect(0, 0, w, h))
	s.upscale(dst, src)
	return dst, nil
}

// Scaler upscales frame after frame. It keeps every buffer it needs for the
// last geometry it saw (source size, output size, with or without alpha), so
// that a stream of same-sized frames allocates nothing after the first.
//
// A Scaler is for one goroutine at a time; it starts and joins its own
// workers inside Upscale and holds none between calls.
type Scaler struct {
	opt Options

	f       *frame
	alpha   bool
	workers int // as asked for the cached frame: GOMAXPROCS may change

	// The picture being processed, for the workers.
	src        image.Image
	dst        *image.RGBA
	converting bool
	active     int
	jobs       []func()
	emitFn     emitFn
	wg         sync.WaitGroup
}

// NewScaler returns a Scaler with the given options; nil means
// DefaultOptions. The options are copied.
func NewScaler(opt *Options) *Scaler {
	if opt == nil {
		opt = DefaultOptions()
	}
	s := &Scaler{opt: *opt}
	s.emitFn = s.emit
	return s
}

// check refuses, before anything is allocated, what cannot be scaled: a
// source or an output outside the limits, a sharpness that is not a number.
func (s *Scaler) check(src image.Image, ow, oh int) error {
	sb := src.Bounds()
	if err := checkSizes(sb.Dx(), sb.Dy(), ow, oh); err != nil {
		return err
	}
	if s.opt.Sharpness != s.opt.Sharpness || s.opt.Sharpness > 64 {
		return ErrSharp
	}
	return nil
}

// workerCount is the number of bands for oh output rows.
func workerCount(asked, oh int) int {
	if asked <= 0 {
		asked = runtime.GOMAXPROCS(0)
	}
	return min(asked, MaxWorkers, oh)
}

// Upscale scales src to the size of dst and writes the result into dst,
// which is opaque when src is. The limits are those of the package-level
// Upscale. dst must not share memory with src.
func (s *Scaler) Upscale(dst *image.RGBA, src image.Image) error {
	if src == nil || dst == nil {
		return ErrNilImage
	}
	ow, oh := dst.Rect.Dx(), dst.Rect.Dy()
	if err := s.check(src, ow, oh); err != nil {
		return err
	}
	// A hand-built dst may state a rectangle its buffer does not hold, or a
	// stride under a row: the bands would write outside it, or over one
	// another, from goroutines whose panic nobody can recover.
	if dst.Stride < 4*ow || int64(len(dst.Pix)) < int64(oh-1)*int64(dst.Stride)+int64(4*ow) {
		return ErrDst
	}
	s.upscale(dst, src)
	return nil
}

// upscale is Upscale once the picture has been checked.
func (s *Scaler) upscale(dst *image.RGBA, src image.Image) {
	sb, db := src.Bounds(), dst.Bounds()
	sw, sh, ow, oh := sb.Dx(), sb.Dy(), db.Dx(), db.Dy()
	alpha, concurrent := srcKind(src)
	n := workerCount(s.opt.Workers, oh)
	if f := s.f; f == nil || f.p.w != sw || f.p.h != sh || f.ow != ow || f.oh != oh || s.alpha != alpha || s.workers != n {
		s.f, s.alpha, s.workers = newFrame(newPlanes(sw, sh, alpha), ow, oh, n), alpha, n
		s.jobs = make([]func(), n)
		for i := range s.jobs {
			s.jobs[i] = func() { s.job(i) }
		}
	}
	s.src, s.dst = src, dst
	s.converting = true
	if concurrent {
		s.fork(n)
	} else {
		s.fork(1)
	}
	s.f.p.padRows()
	s.converting = false
	s.fork(n)
	s.src, s.dst = nil, nil
}

// fork runs the current phase on n workers, the caller being the first, and
// waits for them.
func (s *Scaler) fork(n int) {
	s.active = n
	s.wg.Add(n - 1)
	for i := 1; i < n; i++ {
		go s.jobs[i]()
	}
	s.jobs[0]()
	s.wg.Wait()
}

// job is worker i's share of the current phase: a band of source rows to
// convert, or a band of output rows to compute.
func (s *Scaler) job(i int) {
	f, n := s.f, s.active
	if s.converting {
		f.p.convert(s.src, f.p.h*i/n, f.p.h*(i+1)/n)
	} else {
		f.band(f.wk[i], f.oh*i/n, f.oh*(i+1)/n, s.opt.Sharpness, s.emitFn)
	}
	if i > 0 {
		s.wg.Done()
	}
}

// emit writes one finished row into the destination.
func (s *Scaler) emit(y int, r, g, b, a []float32) {
	dst, w := s.dst, s.f.ow
	o := dst.PixOffset(dst.Rect.Min.X, dst.Rect.Min.Y+y)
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
