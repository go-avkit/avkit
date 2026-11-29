package upscale

// Port of FsrRcasF (ffx_fsr1.h, 32-bit float path, no denoise, no alpha
// pass-through), Copyright (c) 2021 Advanced Micro Devices, Inc., MIT
// licence (LICENSE-FSR1.txt).

import (
	"image"
	"math"
	"sync"
)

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

// emitFn receives one finished output row; a is nil for opaque sources. The
// slices are the worker's and are overwritten by its next row. Bands run
// concurrently, so it is called from several goroutines, each with its own
// rows y.
type emitFn func(y int, r, g, b, a []float32)

// worker is what one goroutine needs to compute a band of output rows.
type worker struct {
	easu  easuRower
	ring  [3]rowBuf // EASU rows oy-1..oy+1
	out   rowBuf    // the sharpened row
	alpha []float32 // nil for opaque sources
}

// frame is everything a geometry needs: the source planes, the phase tables
// of both axes and the workers' buffers. It is reused from picture to
// picture as long as the geometry holds.
type frame struct {
	p      *planes
	ow, oh int
	ax, ay axis
	wk     []*worker
}

func newFrame(p *planes, ow, oh, workers int) *frame {
	f := &frame{p: p, ow: ow, oh: oh, ax: newAxis(p.w, ow), ay: newAxis(p.h, oh), wk: make([]*worker, workers)}
	for i := range f.wk {
		w := &worker{easu: newEasuFn(p, f.ax, ow), ring: [3]rowBuf{newRow(ow), newRow(ow), newRow(ow)}, out: newRow(ow)}
		if p.a != nil {
			w.alpha = make([]float32, ow)
		}
		f.wk[i] = w
	}
	return f
}

func (f *frame) easuRow(w *worker, oy int, dst rowBuf) {
	w.easu(int(f.ay.fp[oy]), f.ay.pp[oy], dst.r, dst.g, dst.b)
}

// alphaRow is the bilinear alpha of output row oy, at the same sample
// position as the colour: nil, after no work, for an opaque source.
func (f *frame) alphaRow(w *worker, oy int) []float32 {
	p := f.p
	fy, py := int(f.ay.fp[oy]), f.ay.pp[oy]
	r0, r1 := p.at(0, fy), p.at(0, fy+1)
	for ox := range w.alpha {
		fx, px := int(f.ax.fp[ox]), f.ax.pp[ox]
		top := p.a[r0+fx]*(1-px) + p.a[r0+fx+1]*px
		bot := p.a[r1+fx]*(1-px) + p.a[r1+fx+1]*px
		w.alpha[ox] = top*(1-py) + bot*py
	}
	return w.alpha
}

// band executes EASU then (when sharp >= 0) RCAS for the output rows
// y0..y1-1, streaming one row at a time to emit.
//
// RCAS reads the EASU rows above and below, clamped to the FRAME and not to
// the band: a band computes the EASU row before its first and after its last
// itself. An EASU row is a function of the source and of its own index only,
// so the neighbouring band computes the very same values and the result does
// not depend on where the bands are cut.
func (f *frame) band(w *worker, y0, y1 int, sharp float32, emit emitFn) {
	if sharp < 0 {
		for oy := y0; oy < y1; oy++ {
			f.easuRow(w, oy, w.out)
			emit(oy, w.out.r, w.out.g, w.out.b, f.alphaRow(w, oy))
		}
		return
	}
	k := rcasScale(sharp)
	computed := max(y0-1, 0) - 1
	for oy := y0; oy < y1; oy++ {
		for computed < min(oy+1, f.oh-1) {
			computed++
			f.easuRow(w, computed, w.ring[computed%3])
		}
		u, m, d := w.ring[max(oy-1, 0)%3], w.ring[oy%3], w.ring[min(oy+1, f.oh-1)%3]
		rcasRowFn(f.ow, k, u, m, d, w.out)
		emit(oy, w.out.r, w.out.g, w.out.b, f.alphaRow(w, oy))
	}
}

// runWorkers computes the whole picture of finished planes on the given
// number of goroutines (at least one, at most one per output row).
func runWorkers(p *planes, ow, oh int, sharp float32, workers int, emit emitFn) {
	n := workerCount(workers, oh)
	f := newFrame(p, ow, oh, n)
	var wg sync.WaitGroup
	for i := 1; i < n; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			f.band(f.wk[i], oh*i/n, oh*(i+1)/n, sharp, emit)
		}()
	}
	f.band(f.wk[0], 0, oh/n, sharp, emit)
	wg.Wait()
}

// run is runWorkers on the calling goroutine alone.
func run(p *planes, ow, oh int, sharp float32, emit emitFn) {
	runWorkers(p, ow, oh, sharp, 1, emit)
}

// fromImage converts a whole image to finished planes.
func fromImage(src image.Image) *planes {
	b := src.Bounds()
	alpha, _ := srcKind(src)
	p := newPlanes(b.Dx(), b.Dy(), alpha)
	p.convert(src, 0, p.h)
	p.padRows()
	return p
}
