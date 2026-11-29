// Package fsrref is a float64 transliteration of FsrEasuF and FsrRcasF from
// ffx_fsr1.h (AMD FidelityFX Super Resolution 1.0, MIT licence, copyright (c)
// 2021 Advanced Micro Devices, Inc.; the notice is in ../LICENSE-FSR1.txt).
//
// It is the oracle the fast paths of the upscale package (scalar, vector,
// multicore, GPU) are held to: each must stay within upscale.ErrorBound of
// it. It is written from the C source one pixel at a time, shares no code
// with those paths, and is slow on purpose. FSR's own approximations
// (APrxLoRcpF1, APrxLoRsqF1, APrxMedRcpF1) are part of its definition and are
// applied as bit tricks to float32(x). Edges are clamped.
package fsrref

import "math"

// Image is a W x H picture of RGB samples on a 0..1 scale, in row order.
type Image struct {
	W, H int
	Pix  [][3]float64
}

// New returns a black w x h image.
func New(w, h int) *Image { return &Image{w, h, make([][3]float64, w*h)} }

// At returns the pixel at (x, y), with coordinates clamped to the image.
func (m *Image) At(x, y int) [3]float64 {
	x = min(max(x, 0), m.W-1)
	y = min(max(y, 0), m.H-1)
	return m.Pix[y*m.W+x]
}

func aprxLoRcp(a float64) float64 {
	return float64(math.Float32frombits(0x7ef07ebb - math.Float32bits(float32(a))))
}

func aprxLoRsq(a float64) float64 {
	return float64(math.Float32frombits(0x5f347d74 - math.Float32bits(float32(a))>>1))
}

func aprxMedRcp(a float64) float64 {
	b := float64(math.Float32frombits(0x7ef19fff - math.Float32bits(float32(a))))
	return b * (-b*a + 2)
}

func sat(a float64) float64 { return math.Min(1, math.Max(0, a)) }

func luma(c [3]float64) float64 { return c[2]*0.5 + (c[0]*0.5 + c[1]) }

func easuSet(dir *[2]float64, ln *float64, w float64, a, b, c, d, e float64) {
	lenX := aprxLoRcp(math.Max(math.Abs(d-c), math.Abs(c-b)))
	dirX := d - b
	dir[0] += dirX * w
	lenX = sat(math.Abs(dirX) * lenX)
	lenX *= lenX
	*ln += lenX * w
	lenY := aprxLoRcp(math.Max(math.Abs(e-c), math.Abs(c-a)))
	dirY := e - a
	dir[1] += dirY * w
	lenY = sat(math.Abs(dirY) * lenY)
	lenY *= lenY
	*ln += lenY * w
}

// Phase is the position in a source axis of in samples of output sample i of
// out: (i+0.5)*in/out - 0.5, as its floor f and its fraction num/den, with
// 0 <= num < den. It is exact, in integers. The reference computes it in
// floats, where it lands on an integer whenever in and out, reduced, are both
// odd, and the floor is then decided by rounding: two precisions pick
// footprints one sample apart there, and differ by the local colour range.
func Phase(in, out, i int) (f int, num, den int64) {
	den = 2 * int64(out)
	n := (2*int64(i)+1)*int64(in) - int64(out)
	q := n / den
	if n%den < 0 {
		q-- // floor, not truncation: the first samples lie before the source
	}
	return int(q), n - q*den, den
}

// EASUPixel is FsrEasuF for the output pixel (ox, oy) of an ow x oh result.
func EASUPixel(m *Image, ow, oh, ox, oy int) [3]float64 {
	X, nx, dx := Phase(m.W, ow, ox)
	Y, ny, dy := Phase(m.H, oh, oy)
	ppx, ppy := float64(nx)/float64(dx), float64(ny)/float64(dy)
	T := func(dx, dy int) [3]float64 { return m.At(X+dx, Y+dy) }
	b, c := T(0, -1), T(1, -1)
	e, f, g, h := T(-1, 0), T(0, 0), T(1, 0), T(2, 0)
	i, j, k, l := T(-1, 1), T(0, 1), T(1, 1), T(2, 1)
	n, o := T(0, 2), T(1, 2)
	bL, cL, eL, fL, gL, hL := luma(b), luma(c), luma(e), luma(f), luma(g), luma(h)
	iL, jL, kL, lL, nL, oL := luma(i), luma(j), luma(k), luma(l), luma(n), luma(o)
	dir := [2]float64{}
	ln := 0.0
	easuSet(&dir, &ln, (1-ppx)*(1-ppy), bL, eL, fL, gL, jL)
	easuSet(&dir, &ln, ppx*(1-ppy), cL, fL, gL, hL, kL)
	easuSet(&dir, &ln, (1-ppx)*ppy, fL, iL, jL, kL, nL)
	easuSet(&dir, &ln, ppx*ppy, gL, jL, kL, lL, oL)
	dirR := dir[0]*dir[0] + dir[1]*dir[1]
	zro := dirR < 1.0/32768.0
	dirR = aprxLoRsq(dirR)
	if zro {
		dirR = 1
		dir[0] = 1
	}
	dir[0] *= dirR
	dir[1] *= dirR
	ln = ln * 0.5
	ln *= ln
	stretch := (dir[0]*dir[0] + dir[1]*dir[1]) * aprxLoRcp(math.Max(math.Abs(dir[0]), math.Abs(dir[1])))
	len2 := [2]float64{1 + (stretch-1)*ln, 1 - 0.5*ln}
	lob := 0.5 + ((1.0/4.0-0.04)-0.5)*ln
	clp := aprxLoRcp(lob)
	var aC [3]float64
	aW := 0.0
	tap := func(ofx, ofy float64, c [3]float64) {
		ofx -= ppx
		ofy -= ppy
		vx := ofx*dir[0] + ofy*dir[1]
		vy := ofx*-dir[1] + ofy*dir[0]
		vx *= len2[0]
		vy *= len2[1]
		d2 := math.Min(vx*vx+vy*vy, clp)
		wB := 2.0/5.0*d2 - 1
		wA := lob*d2 - 1
		wB *= wB
		wA *= wA
		wB = 25.0/16.0*wB - (25.0/16.0 - 1.0)
		w := wB * wA
		for q := 0; q < 3; q++ {
			aC[q] += c[q] * w
		}
		aW += w
	}
	tap(0, -1, b)
	tap(1, -1, c)
	tap(-1, 1, i)
	tap(0, 1, j)
	tap(0, 0, f)
	tap(-1, 0, e)
	tap(1, 1, k)
	tap(2, 1, l)
	tap(2, 0, h)
	tap(1, 0, g)
	tap(1, 2, o)
	tap(0, 2, n)
	var out [3]float64
	for q := 0; q < 3; q++ {
		mn := math.Min(math.Min(f[q], g[q]), math.Min(j[q], k[q]))
		mx := math.Max(math.Max(f[q], g[q]), math.Max(j[q], k[q]))
		out[q] = math.Min(mx, math.Max(mn, aC[q]/aW))
	}
	return out
}

// gpuMax is max() as GPUs evaluate it: a NaN operand yields the other one.
func gpuMax(a, b float64) float64 {
	if math.IsNaN(a) {
		return b
	}
	if math.IsNaN(b) {
		return a
	}
	return math.Max(a, b)
}

// RCASPixel is FsrRcasF (no denoise) for the pixel (x, y) of m; sharp is the
// linear constant of FsrRcasCon, exp2(-stops).
func RCASPixel(m *Image, x, y int, sharp float64) [3]float64 {
	b, d, e, f, h := m.At(x, y-1), m.At(x-1, y), m.At(x, y), m.At(x+1, y), m.At(x, y+1)
	var mn4, mx4, lobeC [3]float64
	lobe := math.Inf(-1)
	for q := 0; q < 3; q++ {
		mn4[q] = math.Min(math.Min(math.Min(b[q], d[q]), f[q]), h[q])
		mx4[q] = math.Max(math.Max(math.Max(b[q], d[q]), f[q]), h[q])
		hitMin := math.Min(mn4[q], e[q]) * (1 / (4 * mx4[q]))
		hitMax := (1 - math.Max(mx4[q], e[q])) * (1 / (4*mn4[q] - 4))
		lobeC[q] = gpuMax(-hitMin, hitMax)
		lobe = gpuMax(lobe, lobeC[q])
	}
	lobe = gpuMax(-(0.25-1.0/16.0), math.Min(lobe, 0)) * sharp
	rcp := aprxMedRcp(4*lobe + 1)
	var out [3]float64
	for q := 0; q < 3; q++ {
		out[q] = (lobe*b[q] + lobe*d[q] + lobe*h[q] + lobe*f[q] + e[q]) * rcp
	}
	return out
}

// Upscale scales m to ow x oh with EASU and, when stops >= 0, sharpens the
// result with RCAS at that many stops of attenuation (0 is the sharpest).
func Upscale(m *Image, ow, oh int, stops float64) *Image {
	e := New(ow, oh)
	for y := 0; y < oh; y++ {
		for x := 0; x < ow; x++ {
			e.Pix[y*ow+x] = EASUPixel(m, ow, oh, x, y)
		}
	}
	if !(stops >= 0) {
		return e
	}
	sharp := math.Exp2(-stops)
	r := New(ow, oh)
	for y := 0; y < oh; y++ {
		for x := 0; x < ow; x++ {
			r.Pix[y*ow+x] = RCASPixel(e, x, y, sharp)
		}
	}
	return r
}
