package upscale

// Port of FsrRcasF (ffx_fsr1.h, 32-bit float path, no denoise, no alpha
// pass-through), Copyright (c) 2021 Advanced Micro Devices, Inc., MIT
// licence (LICENSE-FSR1.txt).

import "math"

// rcasLimit is FSR_RCAS_LIMIT.
const rcasLimit = 0.25 - 1.0/16.0

// nmax is max() as GPUs evaluate it: a NaN operand yields the other one.
// The reference divides by 4*max(ring) which is 0 on a black ring, so
// 0*inf = NaN does occur and must not poison the lobe.
func nmax(a, b float32) float32 {
	if a != a {
		return b
	}
	if b != b {
		return a
	}
	return fmax(a, b)
}

// rcasRow sharpens one output row from the rows above (u), at (m) and
// below (d), clamping at the left and right edges. It handles the pixels
// lo..hi-1 of a row w pixels wide.
func rcasRow(w, lo, hi int, sharp float32, ur, ug, ub, mr, mg, mb, dr, dg, db, outR, outG, outB []float32) {
	for x := lo; x < hi; x++ {
		xl, xr := max(x-1, 0), min(x+1, w-1)
		bR, bG, bB := ur[x], ug[x], ub[x]
		dR, dG, dB := mr[xl], mg[xl], mb[xl]
		eR, eG, eB := mr[x], mg[x], mb[x]
		fR, fG, fB := mr[xr], mg[xr], mb[xr]
		hR, hG, hB := dr[x], dg[x], db[x]
		mn4R, mn4G, mn4B := fmin(fmin(bR, dR), fmin(fR, hR)), fmin(fmin(bG, dG), fmin(fG, hG)), fmin(fmin(bB, dB), fmin(fB, hB))
		mx4R, mx4G, mx4B := fmax(fmax(bR, dR), fmax(fR, hR)), fmax(fmax(bG, dG), fmax(fG, hG)), fmax(fmax(bB, dB), fmax(fB, hB))
		hitMinR := fmin(mn4R, eR) * (1 / (4 * mx4R))
		hitMinG := fmin(mn4G, eG) * (1 / (4 * mx4G))
		hitMinB := fmin(mn4B, eB) * (1 / (4 * mx4B))
		hitMaxR := (1 - fmax(mx4R, eR)) * (1 / (4*mn4R - 4))
		hitMaxG := (1 - fmax(mx4G, eG)) * (1 / (4*mn4G - 4))
		hitMaxB := (1 - fmax(mx4B, eB)) * (1 / (4*mn4B - 4))
		lobeR := nmax(-hitMinR, hitMaxR)
		lobeG := nmax(-hitMinG, hitMaxG)
		lobeB := nmax(-hitMinB, hitMaxB)
		lobe := nmax(-rcasLimit, fmin(nmax(nmax(lobeR, lobeG), lobeB), 0)) * sharp
		rcp := rcpMed(4*lobe + 1)
		outR[x] = (lobe*bR + lobe*dR + lobe*hR + lobe*fR + eR) * rcp
		outG[x] = (lobe*bG + lobe*dG + lobe*hG + lobe*fG + eG) * rcp
		outB[x] = (lobe*bB + lobe*dB + lobe*hB + lobe*fB + eB) * rcp
	}
}

// The row kernels: scalar here, replaced by the vector ones at init under
// GOEXPERIMENT=simd (easu_simd.go) when the hardware vector fits.
var (
	newEasuFn = newEasuScalar
	rcasRowFn = rcasRowScalar
)

// easuRower computes one output row of EASU: the pixels 0..ow-1, whose "f"
// taps are at source row fy, fractional row position py. One is made per
// frame, so a vector implementation may keep per-frame tables and cache
// per-source-row work across output rows.
type easuRower func(fy int, py float32, dr, dg, db []float32)

func newEasuScalar(p *planes, ax axis, ow int) easuRower {
	return func(fy int, py float32, dr, dg, db []float32) {
		for ox := 0; ox < ow; ox++ {
			dr[ox], dg[ox], db[ox] = easuPixel(p, p.at(int(ax.fp[ox]), fy), ax.pp[ox], py)
		}
	}
}

func rcasRowScalar(w int, sharp float32, u, m, d, out rowBuf) {
	rcasRow(w, 0, w, sharp, u.r, u.g, u.b, m.r, m.g, m.b, d.r, d.g, d.b, out.r, out.g, out.b)
}

// rcasScale converts stops of attenuation to the linear constant
// (FsrRcasCon).
func rcasScale(stops float32) float32 {
	return float32(math.Exp2(float64(-stops)))
}

type rowBuf struct{ r, g, b []float32 }

func newRow(w int) rowBuf {
	s := make([]float32, 3*w)
	return rowBuf{s[:w:w], s[w : 2*w : 2*w], s[2*w:]}
}

// run executes EASU then (when sharp >= 0) RCAS, streaming one output row
// at a time to emit. a is nil for opaque sources.
func run(p *planes, ow, oh int, sharp float32, emit func(y int, r, g, b, a []float32)) {
	ax, ay := newAxis(p.w, ow), newAxis(p.h, oh)
	var alpha []float32
	if p.a != nil {
		alpha = make([]float32, ow)
	}
	easu := newEasuFn(p, ax, ow)
	easuRow := func(oy int, dst rowBuf) {
		easu(int(ay.fp[oy]), ay.pp[oy], dst.r, dst.g, dst.b)
	}
	// Bilinear alpha at the same sample position as the colour.
	alphaFor := func(oy int) []float32 {
		if alpha == nil {
			return nil
		}
		fy, py := int(ay.fp[oy]), ay.pp[oy]
		r0, r1 := p.at(0, fy), p.at(0, fy+1)
		for ox := 0; ox < ow; ox++ {
			fx, px := int(ax.fp[ox]), ax.pp[ox]
			top := p.a[r0+fx]*(1-px) + p.a[r0+fx+1]*px
			bot := p.a[r1+fx]*(1-px) + p.a[r1+fx+1]*px
			alpha[ox] = top*(1-py) + bot*py
		}
		return alpha
	}
	if sharp < 0 {
		row := newRow(ow)
		for oy := 0; oy < oh; oy++ {
			easuRow(oy, row)
			emit(oy, row.r, row.g, row.b, alphaFor(oy))
		}
		return
	}
	k := rcasScale(sharp)
	// Ring of three EASU rows, plus the sharpened output row.
	ring := [3]rowBuf{newRow(ow), newRow(ow), newRow(ow)}
	out := newRow(ow)
	computed := -1
	for oy := 0; oy < oh; oy++ {
		for computed < min(oy+1, oh-1) {
			computed++
			easuRow(computed, ring[computed%3])
		}
		u, m, d := ring[max(oy-1, 0)%3], ring[oy%3], ring[min(oy+1, oh-1)%3]
		rcasRowFn(ow, k, u, m, d, out)
		emit(oy, out.r, out.g, out.b, alphaFor(oy))
	}
}
