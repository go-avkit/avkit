//go:build goexperiment.simd

package upscale

import "simd"

// Vector EASU (GOEXPERIMENT=simd, Go 1.27): the portable simd package maps to
// AVX2 on amd64 and NEON on arm64. The 12 taps of each output pixel are
// gathered by scalar loads into [12][maxLanes] stack arrays (there is no
// 2D gather in hardware worth using here), then the direction, length and
// weight arithmetic runs one pixel per lane. Every expression is the scalar
// one of easuPixel, evaluated in the same order, so results differ from it
// only by the compiler's FMA contraction.

const maxLanes = 16

// useVec reports whether easuRowVec can run here: the hardware vector must
// fit the stack buffers.
func useVec() bool { return bc(0).Len() <= maxLanes }

func init() {
	if useVec() {
		easuRowFn, rcasRowFn = easuRowVec, rcasRowVec
	}
}

type tapBuf [12][maxLanes]float32

func ld(a *[maxLanes]float32) simd.Float32s { return simd.LoadFloat32s(a[:]) }

func bc(v float32) simd.Float32s { return simd.BroadcastFloat32s(v) }

func vRcpLo(a simd.Float32s) simd.Float32s {
	return simd.BroadcastUint32s(0x7ef07ebb).Sub(a.ToBits()).BitsToFloat32()
}

func vRsqLo(a simd.Float32s) simd.Float32s {
	return simd.BroadcastUint32s(0x5f347d74).Sub(a.ToBits().ShiftAllRight(1)).BitsToFloat32()
}

func vSat(a simd.Float32s) simd.Float32s { return a.Max(bc(0)).Min(bc(1)) }

// vEasuSet is easuSet, one pixel per lane.
func vEasuSet(dirX, dirY, ln, w, a, b, c, d, e simd.Float32s) (simd.Float32s, simd.Float32s, simd.Float32s) {
	lenX := vRcpLo(d.Sub(c).Abs().Max(c.Sub(b).Abs()))
	dx := d.Sub(b)
	dirX = dirX.Add(dx.Mul(w))
	lenX = vSat(dx.Abs().Mul(lenX))
	lenX = lenX.Mul(lenX)
	ln = ln.Add(lenX.Mul(w))
	lenY := vRcpLo(e.Sub(c).Abs().Max(c.Sub(a).Abs()))
	dy := e.Sub(a)
	dirY = dirY.Add(dy.Mul(w))
	lenY = vSat(dy.Abs().Mul(lenY))
	lenY = lenY.Mul(lenY)
	ln = ln.Add(lenY.Mul(w))
	return dirX, dirY, ln
}

// easuRowVec computes one output row of EASU: the pixels 0..ow-1, whose "f"
// taps are at source row fy, fractional row position py.
func easuRowVec(p *planes, ax axis, fy int, py float32, ow int, dr, dg, db []float32) {
	var tl, tr, tg, tb tapBuf
	var ppxs, out [maxLanes]float32
	n := bc(0).Len()
	one, zero := bc(1), bc(0)
	ppy := bc(py)
	for x0 := 0; x0 < ow; x0 += n {
		cnt := min(n, ow-x0)
		for j := 0; j < n; j++ {
			ox := x0 + min(j, cnt-1) // spare lanes repeat the last pixel
			base := p.at(int(ax.fp[ox]), fy)
			ppxs[j] = ax.pp[ox]
			for k, off := range p.tapOff {
				i := base + off
				tl[k][j], tr[k][j], tg[k][j], tb[k][j] = p.l[i], p.r[i], p.g[i], p.b[i]
			}
		}
		ppx := ld(&ppxs)
		// Luma taps by the reference's names.
		bL, cL, iL, jL, fL, eL := ld(&tl[0]), ld(&tl[1]), ld(&tl[2]), ld(&tl[3]), ld(&tl[4]), ld(&tl[5])
		kL, lL, hL, gL, oL, nL := ld(&tl[6]), ld(&tl[7]), ld(&tl[8]), ld(&tl[9]), ld(&tl[10]), ld(&tl[11])

		ipx, ipy := one.Sub(ppx), one.Sub(ppy)
		dirX, dirY, ln := zero, zero, zero
		dirX, dirY, ln = vEasuSet(dirX, dirY, ln, ipx.Mul(ipy), bL, eL, fL, gL, jL)
		dirX, dirY, ln = vEasuSet(dirX, dirY, ln, ppx.Mul(ipy), cL, fL, gL, hL, kL)
		dirX, dirY, ln = vEasuSet(dirX, dirY, ln, ipx.Mul(ppy), fL, iL, jL, kL, nL)
		dirX, dirY, ln = vEasuSet(dirX, dirY, ln, ppx.Mul(ppy), gL, jL, kL, lL, oL)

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
			offx, offy := bc(tapDX[k]).Sub(ppx), bc(tapDY[k]).Sub(ppy)
			vx := offx.Mul(dirX).Add(offy.Mul(dirY)).Mul(lx)
			vy := offx.Mul(dirY.Neg()).Add(offy.Mul(dirX)).Mul(ly)
			d2 := vx.Mul(vx).Add(vy.Mul(vy)).Min(clp)
			wB := bc(2.0 / 5.0).Mul(d2).Sub(one)
			wA := lob.Mul(d2).Sub(one)
			wB = wB.Mul(wB)
			wA = wA.Mul(wA)
			wB = bc(25.0 / 16.0).Mul(wB).Sub(bc(25.0/16.0 - 1.0))
			w := wB.Mul(wA)
			aR = aR.Add(ld(&tr[k]).Mul(w))
			aG = aG.Add(ld(&tg[k]).Mul(w))
			aB = aB.Add(ld(&tb[k]).Mul(w))
			aW = aW.Add(w)
		}
		rcp := one.Div(aW)
		vFinish(aR, rcp, &tr, &out, dr[x0:x0+cnt])
		vFinish(aG, rcp, &tg, &out, dg[x0:x0+cnt])
		vFinish(aB, rcp, &tb, &out, db[x0:x0+cnt])
	}
}

// vFinish normalises one channel and dering-clamps it to the range of the
// four nearest pixels f, g, j, k (taps 4, 9, 3, 6).
func vFinish(a, rcp simd.Float32s, t *tapBuf, out *[maxLanes]float32, dst []float32) {
	f, g, j, k := ld(&t[4]), ld(&t[9]), ld(&t[3]), ld(&t[6])
	lo, hi := f.Min(g).Min(j.Min(k)), f.Max(g).Max(j.Max(k))
	a.Mul(rcp).Max(lo).Min(hi).Store(out[:])
	copy(dst, out[:])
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
