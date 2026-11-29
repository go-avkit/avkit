//go:build goexperiment.simd && amd64

package upscale

import (
	"simd"
	"simd/archsimd"
)

// lanes is the portable vector length, 16 only with AVX-512.
func lanes() int { return simd.BroadcastFloat32s(0).Len() }

// The gather of the EASU colour taps with AVX-512 permutes. Scaling up, the
// column table fx steps by 0 or 1 per output pixel, so the 16 outputs of a
// block read at most 16 consecutive source floats, plus 3 for the taps around
// them: two vector loads cover the window and one ConcatPermute per tap picks
// the 16 lanes, with an index vector computed once per frame and block.

// usePerm switches e to the permute gather when it applies.
func usePerm(e *easuVec) {
	if g, l := permGather(e); g != nil {
		e.gather, e.lerp = g, l
	}
}

// permOK reports whether the permute gather may run here; a variable so a
// test can cover the scalar fallback.
var permOK = hasAVX512

func hasAVX512() bool { return archsimd.X86.AVX512() }

func permGather(e *easuVec) (gather func(s *bandRow, o int), lerp func(s *bandRow)) {
	const n = 16
	if e.n != n || lanes() != n || !permOK() {
		return nil, nil
	}
	nb := e.owp / n
	base := make([]int, nb)
	idx := make([]uint32, nb*4*n)
	for b := range nb {
		f0 := e.fx[b*n]
		base[b] = int(f0) - 1
		for l := range n {
			d := e.fx[b*n+l] - f0
			if d > n-1 { // fx never decreases
				return nil, nil
			}
			for k := range 4 {
				idx[(b*4+k)*n+l] = uint32(d) + uint32(k)
			}
		}
	}
	gather = func(s *bandRow, o int) {
		p := e.p
		// Reslice to the capacity: newPlanes leaves vecSlack floats past each plane.
		for c, src := range [nCh][]float32{p.r[:cap(p.r)], p.g[:cap(p.g)], p.b[:cap(p.b)]} {
			for b, bs := range base {
				w := src[o+bs:]
				lo, hi := archsimd.LoadFloat32x16(w), archsimd.LoadFloat32x16(w[n:])
				for k := range 4 {
					lo.ConcatPermute(hi, archsimd.LoadUint32x16(idx[(b*4+k)*n:])).Store(s.col[c][k][b*n:])
				}
			}
		}
	}
	// The analysis row holds source column x at index x+1: the window starts at
	// base+2 = fx+1 (never negative), where tap k=0 is sa[f+1] and k=1 is sa[f+2].
	lerp = func(s *bandRow) {
		for a, sa := range e.sa {
			sa = sa[:cap(sa)]
			for b, bs := range base {
				w := sa[bs+2:]
				lo, hi := archsimd.LoadFloat32x16(w), archsimd.LoadFloat32x16(w[n:])
				px := archsimd.LoadFloat32x16(e.ppx[b*n:])
				v0 := lo.ConcatPermute(hi, archsimd.LoadUint32x16(idx[(b*4)*n:]))
				v1 := lo.ConcatPermute(hi, archsimd.LoadUint32x16(idx[(b*4+1)*n:]))
				v0.Mul(archsimd.BroadcastFloat32x16(1).Sub(px)).Add(v1.Mul(px)).Store(s.an[a][b*n:])
			}
		}
	}
	return gather, lerp
}
