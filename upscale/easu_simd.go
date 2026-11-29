//go:build goexperiment.simd

package upscale

import (
	"simd"
	"unsafe"
)

// Vector EASU (GOEXPERIMENT=simd, Go 1.27): the portable simd package maps to
// AVX2 on amd64 and NEON on arm64. The vector lanes run along an output row.
//
// The 12 taps of an output pixel sit at fixed offsets around the integer
// position of its "f" tap, and that position (the column phase table, ax)
// is the same for every output row. So the gather is done once per SOURCE
// row, not once per output pixel: for each source row and each column offset
// dx in -1..2 an array holds src[fx[ox]+dx] for every output column ox,
// and the taps of a whole vector of pixels are then plain contiguous loads.
// Consecutive output rows share most of their four source rows, so a ring of
// four rows serves them all.
//
// Every expression is the scalar one of easuPixel, evaluated in the same
// order, so results differ from it only by the compiler's FMA contraction.

// useVec reports whether the vector kernels are worth using here.
func useVec() bool { return bc(0).Len() >= 4 }

func init() {
	if useVec() {
		newEasuFn, rcasRowFn, packOpaqueFn = newEasuVec, rcasRowVec, packOpaqueVec
	}
}

func bc(v float32) simd.Float32s { return simd.BroadcastFloat32s(v) }

func vRcpLo(a simd.Float32s) simd.Float32s {
	return simd.BroadcastUint32s(0x7ef07ebb).Sub(a.ToBits()).BitsToFloat32()
}

func vRsqLo(a simd.Float32s) simd.Float32s {
	return simd.BroadcastUint32s(0x5f347d74).Sub(a.ToBits().ShiftAllRight(1)).BitsToFloat32()
}

func vSat(a simd.Float32s) simd.Float32s { return a.Max(bc(0)).Min(bc(1)) }

// vEasuSet is the per-corner part of easuSet, one pixel per lane: the
// gradient (dx, dy) and the length term lenX^2 + lenY^2 of the five luma
// taps of a "+" shape
//
//	  a
//	b c d
//	  e
//
// They depend on the source pixel alone, not on the output pixel, so they
// are computed once per source pixel and then interpolated (the weights of
// FsrEasuSetF are bilinear in the fractional position).
func vEasuSet(a, b, c, d, e simd.Float32s) (dx, dy, ln simd.Float32s) {
	lenX := vRcpLo(d.Sub(c).Abs().Max(c.Sub(b).Abs()))
	dx = d.Sub(b)
	lenX = vSat(dx.Abs().Mul(lenX))
	lenX = lenX.Mul(lenX)
	lenY := vRcpLo(e.Sub(c).Abs().Max(c.Sub(a).Abs()))
	dy = e.Sub(a)
	lenY = vSat(dy.Abs().Mul(lenY))
	lenY = lenY.Mul(lenY)
	return dx, dy, lenX.Add(lenY)
}

// Channels of a band row.
const (
	chR = iota
	chG
	chB
	nCh
)

// bandRow is one source row expanded to output columns: col[ch][dx+1][ox] is
// the value at source column fx[ox]+dx, for dx -1..2, and an[0..2][ox] the
// gradient dx, dy and length term interpolated in x at the pixel's position.
type bandRow struct {
	y   int
	col [nCh][4][]float32
	an  [3][]float32
}

// bandRows are the four source rows fy-1..fy+2 of an output row.
type bandRows [4]*bandRow

// easuVec is the per-frame state of the vector EASU.
type easuVec struct {
	p       *planes
	ow, owp int       // output width, and it rounded up to whole vectors
	n       int       // vector length
	fx      []int32   // integer position of the "f" tap per output column (padded)
	ppx     []float32 // fractional position per output column (padded)
	ring    [4]bandRow
	sa      [3][]float32  // analysis of the source row being filled, index x+1
	offx    [12][]float32 // tapDX[k] - ppx per output column (padded)
	gather  func(s *bandRow, o int)
	lerp    func(s *bandRow)
}

func newEasuVec(p *planes, ax axis, ow int) easuRower { return newEasuState(p, ax, ow).row }

func newEasuState(p *planes, ax axis, ow int) *easuVec {
	n := bc(0).Len()
	e := &easuVec{p: p, ow: ow, n: n, owp: (ow + n - 1) / n * n}
	e.fx, e.ppx = make([]int32, e.owp), make([]float32, e.owp)
	for ox := range e.fx {
		j := min(ox, ow-1) // spare lanes repeat the last pixel
		e.fx[ox], e.ppx[ox] = ax.fp[j], ax.pp[j]
	}
	for k := range e.offx {
		e.offx[k] = make([]float32, e.owp)
		for ox, px := range e.ppx {
			e.offx[k][ox] = tapDX[k] - px
		}
	}
	buf := make([]float32, len(e.ring)*(nCh*4+3)*e.owp)
	for i := range e.ring {
		e.ring[i].y = -1 << 30
		for c := range e.ring[i].col {
			for d := range e.ring[i].col[c] {
				e.ring[i].col[c][d], buf = buf[:e.owp:e.owp], buf[e.owp:]
			}
		}
		for a := range e.ring[i].an {
			e.ring[i].an[a], buf = buf[:e.owp:e.owp], buf[e.owp:]
		}
	}
	sl := p.w + 2 + n + vecSlack // analysis row, with slack for 32-float window loads
	sbuf := make([]float32, 3*sl)
	for a := range e.sa {
		e.sa[a], sbuf = sbuf[:sl:sl], sbuf[sl:]
	}
	e.gather, e.lerp = e.gatherScalar, e.lerpScalar
	if newPermGather != nil {
		if g, l := newPermGather(e); g != nil {
			e.gather, e.lerp = g, l
		}
	}
	return e
}

// analyse computes the EASU analysis of every source pixel of row y, for the
// columns -1..w (the corners a bilinear footprint can touch).
func (e *easuVec) analyse(y int) {
	p := e.p
	l := p.l[:len(p.l)+vecSlack] // the slack newPlanes left past the plane
	ld := func(x, dy int) simd.Float32s { return simd.LoadFloat32s(l[p.at(x, y+dy):]) }
	for x := -1; x < p.w+1; x += e.n {
		dx, dy, ln := vEasuSet(ld(x, -1), ld(x-1, 0), ld(x, 0), ld(x+1, 0), ld(x, 1))
		dx.Store(e.sa[0][x+1:])
		dy.Store(e.sa[1][x+1:])
		ln.Store(e.sa[2][x+1:])
	}
}

// gatherScalar expands the colour taps of the source row at buffer offset o
// into s, one element at a time.
func (e *easuVec) gatherScalar(s *bandRow, o int) {
	p := e.p
	for c, src := range [nCh][]float32{p.r, p.g, p.b} {
		c0, c1, c2, c3 := s.col[c][0], s.col[c][1], s.col[c][2], s.col[c][3]
		for ox, f := range e.fx {
			i := o + int(f)
			c0[ox], c1[ox], c2[ox], c3[ox] = src[i-1], src[i], src[i+1], src[i+2]
		}
	}
}

// newPermGather, when set (easu_perm_amd64.go), returns a faster gather for
// this frame's column table, or nil when the hardware or the table does not fit.
var newPermGather func(e *easuVec) (gather func(s *bandRow, o int), lerp func(s *bandRow))

// fill expands source row y into s.
func (e *easuVec) fill(s *bandRow, y int) {
	s.y = y
	p := e.p
	e.gather(s, p.at(0, y))
	if y < -1 || y > p.h { // never the f or j row of an output pixel
		return
	}
	e.analyse(y)
	e.lerp(s)
}

// lerpScalar interpolates the analysis of the source row in x into s.an.
func (e *easuVec) lerpScalar(s *bandRow) {
	for a, sa := range e.sa {
		an := s.an[a]
		for ox, f := range e.fx {
			px := e.ppx[ox]
			an[ox] = sa[f+1]*(1-px) + sa[f+2]*px
		}
	}
}

// tap returns tap k of channel c for the pixels starting at output x0.
func (rows *bandRows) tap(c, k, x0 int) simd.Float32s {
	return simd.LoadFloat32s(rows[int(tapDY[k])+1].col[c][int(tapDX[k])+1][x0:])
}

// row is the easuRower of the vector kernel.
func (e *easuVec) row(fy int, py float32, dr, dg, db []float32) {
	var rows bandRows // source rows fy-1..fy+2
	for k := range rows {
		y := fy - 1 + k
		rows[k] = &e.ring[(y+4)&3]
		if rows[k].y != y {
			e.fill(rows[k], y)
		}
	}
	var rc rowConst
	rc.one, rc.zero, rc.ppy = bc(1), bc(0), bc(py)
	rc.ipy = rc.one.Sub(rc.ppy)
	rc.c04, rc.c2516, rc.c2516m = bc(2.0/5.0), bc(25.0/16.0), bc(25.0/16.0-1.0)
	for k := range rc.offy {
		rc.offy[k] = bc(tapDY[k] - py)
	}
	for x0 := 0; x0 < e.owp; x0 += e.n {
		e.block(&rows, &rc, x0, dr, dg, db)
	}
}

// rowConst holds the broadcasts that are the same for every vector of an
// output row, made once per row rather than once per vector.
type rowConst struct {
	one, zero, ppy, ipy simd.Float32s
	c04, c2516, c2516m  simd.Float32s
	offy                [12]simd.Float32s
}

// block computes the pixels x0.. of an output row (one vector's worth).
func (e *easuVec) block(rows *bandRows, rc *rowConst, x0 int, dr, dg, db []float32) {
	one, zero, ppy, ipy := rc.one, rc.zero, rc.ppy, rc.ipy
	{
		// Gradient and length: the bilinear blend of the analyses of the four
		// source pixels f, g, j, k, already blended in x per source row.
		top, bot := rows[1], rows[2]
		dirX := ipy.Mul(simd.LoadFloat32s(top.an[0][x0:])).Add(ppy.Mul(simd.LoadFloat32s(bot.an[0][x0:])))
		dirY := ipy.Mul(simd.LoadFloat32s(top.an[1][x0:])).Add(ppy.Mul(simd.LoadFloat32s(bot.an[1][x0:])))
		ln := ipy.Mul(simd.LoadFloat32s(top.an[2][x0:])).Add(ppy.Mul(simd.LoadFloat32s(bot.an[2][x0:])))

		dirR := dirX.Mul(dirX).Add(dirY.Mul(dirY))
		small := dirR.Less(bc(1.0 / 32768.0))
		dirR = one.IfElse(small, vRsqLo(dirR))
		dirX = one.IfElse(small, dirX)
		dirX = dirX.Mul(dirR)
		dirY = dirY.Mul(dirR)
		ln = ln.Mul(bc(0.5))
		ln = ln.Mul(ln)
		stretch := dirX.Mul(dirX).Add(dirY.Mul(dirY)).Mul(vRcpLo(dirX.Abs().Max(dirY.Abs())))
		lx := one.Add(stretch.Sub(one).Mul(ln))
		ly := one.Add(bc(-0.5).Mul(ln))
		lob := bc(0.5).Add(bc((1.0/4.0 - 0.04) - 0.5).Mul(ln))
		clp := vRcpLo(lob)

		aR, aG, aB, aW := zero, zero, zero, zero
		for k := range tapDX {
			offx := simd.LoadFloat32s(e.offx[k][x0:])
			vx := offx.Mul(dirX).Add(rc.offy[k].Mul(dirY)).Mul(lx)
			vy := offx.Mul(dirY.Neg()).Add(rc.offy[k].Mul(dirX)).Mul(ly)
			d2 := vx.Mul(vx).Add(vy.Mul(vy)).Min(clp)
			wB := rc.c04.Mul(d2).Sub(one)
			wA := lob.Mul(d2).Sub(one)
			wB = wB.Mul(wB)
			wA = wA.Mul(wA)
			wB = rc.c2516.Mul(wB).Sub(rc.c2516m)
			w := wB.Mul(wA)
			aR = aR.Add(rows.tap(chR, k, x0).Mul(w))
			aG = aG.Add(rows.tap(chG, k, x0).Mul(w))
			aB = aB.Add(rows.tap(chB, k, x0).Mul(w))
			aW = aW.Add(w)
		}
		rcp := one.Div(aW)
		vFinish(aR, rcp, rows.tap(chR, 4, x0), rows.tap(chR, 9, x0), rows.tap(chR, 3, x0), rows.tap(chR, 6, x0), dr[x0:])
		vFinish(aG, rcp, rows.tap(chG, 4, x0), rows.tap(chG, 9, x0), rows.tap(chG, 3, x0), rows.tap(chG, 6, x0), dg[x0:])
		vFinish(aB, rcp, rows.tap(chB, 4, x0), rows.tap(chB, 9, x0), rows.tap(chB, 3, x0), rows.tap(chB, 6, x0), db[x0:])
	}
}

// vFinish normalises one channel, dering-clamps it to the range of the four
// nearest pixels f, g, j, k and stores the pixels that fit in dst.
func vFinish(a, rcp, f, g, j, k simd.Float32s, dst []float32) {
	lo, hi := f.Min(g).Min(j.Min(k)), f.Max(g).Max(j.Max(k))
	v := a.Mul(rcp).Max(lo).Min(hi)
	if len(dst) >= v.Len() {
		v.Store(dst)
	} else {
		v.StorePart(dst)
	}
}

// vQ8 is q8, one value per lane, as int32 0..255: NaN and values at or
// below 0 give 0.
func vQ8(v simd.Float32s) simd.Int32s {
	t := v.Mul(bc(255)).Add(bc(0.5)).Masked(v.Greater(bc(0)))
	return t.Min(bc(255)).ConvertToInt32()
}

// packOpaqueVec is packOpaque with each vector of pixels packed into
// little-endian 0xAABBGGRR words, which is the RGBA byte order.
func packOpaqueVec(d []byte, r, g, b []float32) {
	n := bc(0).Len()
	x := 0
	if len(r) >= n {
		words := unsafe.Slice((*int32)(unsafe.Pointer(&d[0])), len(r))
		a := simd.BroadcastInt32s(-1 << 24) // 0xFF000000
		for ; x+n <= len(r); x += n {
			w := vQ8(simd.LoadFloat32s(r[x:])).Or(vQ8(simd.LoadFloat32s(g[x:])).ShiftAllLeft(8))
			w.Or(vQ8(simd.LoadFloat32s(b[x:])).ShiftAllLeft(16)).Or(a).Store(words[x:])
		}
	}
	packOpaque(d[4*x:], r[x:], g[x:], b[x:])
}

// vnmax is nmax, one pixel per lane: a NaN operand yields the other one.
func vnmax(a, b simd.Float32s) simd.Float32s {
	r := a.Max(b)
	r = b.IfElse(a.NotEqual(a), r)
	return a.IfElse(b.NotEqual(b), r)
}

// rcasRowVec is rcasRow for the whole row: the interior in vectors, the
// first pixel and the ragged tail by the scalar code (edge clamping).
func rcasRowVec(w int, sharp float32, u, m, d, out rowBuf) {
	n := bc(0).Len()
	x := min(1, w)
	rcasRow(w, 0, x, sharp, u.r, u.g, u.b, m.r, m.g, m.b, d.r, d.g, d.b, out.r, out.g, out.b)
	one, four, vsharp := bc(1), bc(4), bc(sharp)
	for ; x+n+1 <= w; x += n {
		var lobe simd.Float32s
		var chans [3]struct{ b, dd, e, f, h simd.Float32s }
		for c, p := range [3][4][]float32{{u.r, m.r, d.r, out.r}, {u.g, m.g, d.g, out.g}, {u.b, m.b, d.b, out.b}} {
			b, dd, e, f, h := simd.LoadFloat32s(p[0][x:]), simd.LoadFloat32s(p[1][x-1:]), simd.LoadFloat32s(p[1][x:]), simd.LoadFloat32s(p[1][x+1:]), simd.LoadFloat32s(p[2][x:])
			chans[c] = struct{ b, dd, e, f, h simd.Float32s }{b, dd, e, f, h}
			mn4, mx4 := b.Min(dd).Min(f.Min(h)), b.Max(dd).Max(f.Max(h))
			hitMin := mn4.Min(e).Mul(one.Div(four.Mul(mx4)))
			hitMax := one.Sub(mx4.Max(e)).Mul(one.Div(four.Mul(mn4).Sub(four)))
			l := vnmax(hitMin.Neg(), hitMax)
			if c == 0 {
				lobe = l
			} else {
				lobe = vnmax(lobe, l)
			}
		}
		lobe = vnmax(bc(-rcasLimit), lobe.Min(bc(0))).Mul(vsharp)
		den := four.Mul(lobe).Add(one)
		bb := simd.BroadcastUint32s(0x7ef19fff).Sub(den.ToBits()).BitsToFloat32()
		rcp := bb.Mul(bb.Neg().Mul(den).Add(bc(2)))
		for c, o := range [3][]float32{out.r, out.g, out.b} {
			s := chans[c]
			lobe.Mul(s.b).Add(lobe.Mul(s.dd)).Add(lobe.Mul(s.h)).Add(lobe.Mul(s.f)).Add(s.e).Mul(rcp).Store(o[x:])
		}
	}
	rcasRow(w, x, w, sharp, u.r, u.g, u.b, m.r, m.g, m.b, d.r, d.g, d.b, out.r, out.g, out.b)
}
