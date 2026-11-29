package upscale

// Port of FsrEasuF (ffx_fsr1.h, 32-bit float path), Copyright (c) 2021
// Advanced Micro Devices, Inc., MIT licence (LICENSE-FSR1.txt).

import "math"

// FSR's integer-trick approximations (ffx_a.h, APrxLoRcpF1 and friends).
func rcpLo(a float32) float32 {
	return math.Float32frombits(0x7ef07ebb - math.Float32bits(a))
}

func rsqLo(a float32) float32 {
	return math.Float32frombits(0x5f347d74 - math.Float32bits(a)>>1)
}

func rcpMed(a float32) float32 {
	b := math.Float32frombits(0x7ef19fff - math.Float32bits(a))
	return b * (-b*a + 2)
}

// fmin and fmax are the builtins, named so the kernels read alike. (The
// comparison forms were measured 28 % slower on amd64: the branches
// mispredict on image data.)
func fmin(a, b float32) float32 { return min(a, b) }

func fmax(a, b float32) float32 { return max(a, b) }

// clamp4 limits v to the range of a, b, c, d.
func clamp4(v, a, b, c, d float32) float32 {
	lo, hi := fmin(fmin(a, b), fmin(c, d)), fmax(fmax(a, b), fmax(c, d))
	return fmin(fmax(v, lo), hi)
}

func sat(a float32) float32 { return fmin(1, fmax(0, a)) }

func abs32(a float32) float32 { return math.Float32frombits(math.Float32bits(a) &^ (1 << 31)) }

// easuSet is FsrEasuSetF: accumulate gradient direction and length for one
// bilinear corner of weight w, from the five luma taps of a "+" shape
//
//	  a
//	b c d
//	  e
func easuSet(dirX, dirY, ln *float32, w, a, b, c, d, e float32) {
	lenX := rcpLo(fmax(abs32(d-c), abs32(c-b)))
	dx := d - b
	*dirX += dx * w
	lenX = sat(abs32(dx) * lenX)
	lenX *= lenX
	*ln += lenX * w
	lenY := rcpLo(fmax(abs32(e-c), abs32(c-a)))
	dy := e - a
	*dirY += dy * w
	lenY = sat(abs32(dy) * lenY)
	lenY *= lenY
	*ln += lenY * w
}

// easuTap is FsrEasuTapF with the colour accumulation applied by the caller.
func easuTap(offx, offy, dirx, diry, lx, ly, lob, clp float32) float32 {
	vx := (offx*dirx + offy*diry) * lx
	vy := (offx*-diry + offy*dirx) * ly
	d2 := fmin(vx*vx+vy*vy, clp)
	wB := 2.0/5.0*d2 - 1
	wA := lob*d2 - 1
	wB *= wB
	wA *= wA
	wB = 25.0/16.0*wB - (25.0/16.0 - 1.0)
	return wB * wA
}

// Tap offsets from "f", in the reference's accumulation order:
// b c i j f e k l h g o n.
var (
	tapDX = [12]float32{0, 1, -1, 0, 0, -1, 1, 2, 2, 1, 1, 0}
	tapDY = [12]float32{-1, -1, 1, 1, 0, 0, 1, 1, 0, 0, 2, 2}
)

// easuPixel evaluates EASU for the output pixel whose "f" tap is at buffer
// index base, with fractional position (ppx, ppy).
func easuPixel(p *planes, base int, ppx, ppy float32) (outR, outG, outB float32) {
	s := p.stride
	// Tap indices, named as in the reference.
	//    b c
	//  e f g h
	//  i j k l
	//    n o
	iB, iC := base-s, base-s+1
	iE, iF, iG, iH := base-1, base, base+1, base+2
	iI, iJ, iK, iL := base+s-1, base+s, base+s+1, base+s+2
	iN, iO := base+2*s, base+2*s+1
	// The result is clamped to the range of the four nearest pixels (f, g,
	// j, k); when they are equal in every channel the range is a point and
	// the result is that colour exactly, so no direction or weight is needed.
	r0, g0, b0 := p.r[iF], p.g[iF], p.b[iF]
	if p.r[iG] == r0 && p.r[iJ] == r0 && p.r[iK] == r0 &&
		p.g[iG] == g0 && p.g[iJ] == g0 && p.g[iK] == g0 &&
		p.b[iG] == b0 && p.b[iJ] == b0 && p.b[iK] == b0 {
		return r0, g0, b0
	}
	l := p.l
	bL, cL, eL, fL, gL, hL := l[iB], l[iC], l[iE], l[iF], l[iG], l[iH]
	iL_, jL, kL, lL, nL, oL := l[iI], l[iJ], l[iK], l[iL], l[iN], l[iO]

	var dirX, dirY, ln float32
	easuSet(&dirX, &dirY, &ln, (1-ppx)*(1-ppy), bL, eL, fL, gL, jL)
	easuSet(&dirX, &dirY, &ln, ppx*(1-ppy), cL, fL, gL, hL, kL)
	easuSet(&dirX, &dirY, &ln, (1-ppx)*ppy, fL, iL_, jL, kL, nL)
	easuSet(&dirX, &dirY, &ln, ppx*ppy, gL, jL, kL, lL, oL)

	dirR := dirX*dirX + dirY*dirY
	if dirR < 1.0/32768.0 {
		dirR, dirX = 1, 1
	} else {
		dirR = rsqLo(dirR)
	}
	dirX *= dirR
	dirY *= dirR
	ln *= 0.5
	ln *= ln
	stretch := (dirX*dirX + dirY*dirY) * rcpLo(fmax(abs32(dirX), abs32(dirY)))
	lx := 1 + (stretch-1)*ln
	ly := 1 + -0.5*ln
	lob := 0.5 + ((1.0/4.0-0.04)-0.5)*ln
	clp := rcpLo(lob)

	var aR, aG, aB, aW float32
	for k := range tapDX {
		i := base + p.tapOff[k]
		w := easuTap(tapDX[k]-ppx, tapDY[k]-ppy, dirX, dirY, lx, ly, lob, clp)
		aR += p.r[i] * w
		aG += p.g[i] * w
		aB += p.b[i] * w
		aW += w
	}
	rcp := 1 / aW
	// Dering against the four nearest: f, g, j, k.
	r := clamp4(aR*rcp, r0, p.r[iG], p.r[iJ], p.r[iK])
	g := clamp4(aG*rcp, g0, p.g[iG], p.g[iJ], p.g[iK])
	b := clamp4(aB*rcp, b0, p.b[iG], p.b[iJ], p.b[iK])
	return r, g, b
}

// axis holds the per-output-coordinate constants of FsrEasuCon.
type axis struct {
	fp []int32   // integer position of the "f" tap
	pp []float32 // fractional position
}

func newAxis(in, out int) axis {
	rcp := float32(1) / float32(out)
	scale := float32(in) * rcp
	off := 0.5*float32(in)*rcp - 0.5
	a := axis{fp: make([]int32, out), pp: make([]float32, out)}
	for i := range a.fp {
		pp := float32(i)*scale + off
		fp := float32(math.Floor(float64(pp)))
		a.fp[i] = int32(fp)
		a.pp[i] = pp - fp
	}
	return a
}
