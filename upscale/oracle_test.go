package upscale

import (
	"math"
	"math/rand"
	"testing"
)

// The oracle is an independent float64 transliteration of FsrEasuF and
// FsrRcasF from ffx_fsr1.h (written from the C source, sharing no code with
// the float32 implementation). FSR's own approximations (APrxLo*) are part
// of its definition and are applied as bit tricks to float32(x).

type img64 struct {
	w, h int
	px   [][3]float64
}

func (m *img64) get(x, y int) [3]float64 {
	x = min(max(x, 0), m.w-1)
	y = min(max(y, 0), m.h-1)
	return m.px[y*m.w+x]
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
func sat64(a float64) float64 { return math.Min(1, math.Max(0, a)) }

func luma64(c [3]float64) float64 { return c[2]*0.5 + (c[0]*0.5 + c[1]) }

func easuSet64(dir *[2]float64, ln *float64, w float64, a, b, c, d, e float64) {
	lenX := aprxLoRcp(math.Max(math.Abs(d-c), math.Abs(c-b)))
	dirX := d - b
	dir[0] += dirX * w
	lenX = sat64(math.Abs(dirX) * lenX)
	lenX *= lenX
	*ln += lenX * w
	lenY := aprxLoRcp(math.Max(math.Abs(e-c), math.Abs(c-a)))
	dirY := e - a
	dir[1] += dirY * w
	lenY = sat64(math.Abs(dirY) * lenY)
	lenY *= lenY
	*ln += lenY * w
}

func easu64(m *img64, ow, oh, ox, oy int) [3]float64 {
	cx := float64(m.w) / float64(ow)
	cy := float64(m.h) / float64(oh)
	ppx := float64(ox)*cx + (0.5*cx - 0.5)
	ppy := float64(oy)*cy + (0.5*cy - 0.5)
	fx, fy := math.Floor(ppx), math.Floor(ppy)
	ppx -= fx
	ppy -= fy
	X, Y := int(fx), int(fy)
	T := func(dx, dy int) [3]float64 { return m.get(X+dx, Y+dy) }
	b, c := T(0, -1), T(1, -1)
	e, f, g, h := T(-1, 0), T(0, 0), T(1, 0), T(2, 0)
	i, j, k, l := T(-1, 1), T(0, 1), T(1, 1), T(2, 1)
	n, o := T(0, 2), T(1, 2)
	bL, cL, eL, fL, gL, hL := luma64(b), luma64(c), luma64(e), luma64(f), luma64(g), luma64(h)
	iL, jL, kL, lL, nL, oL := luma64(i), luma64(j), luma64(k), luma64(l), luma64(n), luma64(o)
	dir := [2]float64{}
	ln := 0.0
	easuSet64(&dir, &ln, (1-ppx)*(1-ppy), bL, eL, fL, gL, jL)
	easuSet64(&dir, &ln, ppx*(1-ppy), cL, fL, gL, hL, kL)
	easuSet64(&dir, &ln, (1-ppx)*ppy, fL, iL, jL, kL, nL)
	easuSet64(&dir, &ln, ppx*ppy, gL, jL, kL, lL, oL)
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

func gpuMax(a, b float64) float64 {
	if math.IsNaN(a) {
		return b
	}
	if math.IsNaN(b) {
		return a
	}
	return math.Max(a, b)
}

func rcas64(m *img64, x, y int, sharp float64) [3]float64 {
	b, d, e, f, h := m.get(x, y-1), m.get(x-1, y), m.get(x, y), m.get(x+1, y), m.get(x, y+1)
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

func oracle(m *img64, ow, oh int, sharp float64, doRcas bool) *img64 {
	e := &img64{ow, oh, make([][3]float64, ow*oh)}
	for y := 0; y < oh; y++ {
		for x := 0; x < ow; x++ {
			e.px[y*ow+x] = easu64(m, ow, oh, x, y)
		}
	}
	if !doRcas {
		return e
	}
	r := &img64{ow, oh, make([][3]float64, ow*oh)}
	for y := 0; y < oh; y++ {
		for x := 0; x < ow; x++ {
			r.px[y*ow+x] = rcas64(e, x, y, sharp)
		}
	}
	return r
}

// testImage builds a deterministic 8-bit-valued image of the given kind.
func testImage(kind string, w, h int, seed int64) *planes {
	rng := rand.New(rand.NewSource(seed))
	p := newPlanes(w, h, false)
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			var r, g, b uint8
			switch kind {
			case "noise":
				r, g, b = uint8(rng.Intn(256)), uint8(rng.Intn(256)), uint8(rng.Intn(256))
			case "edges":
				v := uint8(0)
				if (x/5+y/7)%2 == 0 || (x-y)%9 == 0 {
					v = 255
				}
				r, g, b = v, v/2, 255-v
			case "gradient":
				r, g, b = uint8(x*255/max(w-1, 1)), uint8(y*255/max(h-1, 1)), uint8((x+y)&255)
			case "black":
				r, g, b = 0, 0, 0
				if x == w/2 && y == h/2 {
					r = 200
				}
			default: // "white"
				r, g, b = 255, 255, 255
				if x == w/2 && y == h/2 {
					g = 40
				}
			}
			i := p.at(x, y)
			p.r[i], p.g[i], p.b[i] = lut8[r], lut8[g], lut8[b]
		}
	}
	p.finish()
	return p
}

func (p *planes) to64() *img64 {
	m := &img64{p.w, p.h, make([][3]float64, p.w*p.h)}
	for y := 0; y < p.h; y++ {
		for x := 0; x < p.w; x++ {
			i := p.at(x, y)
			m.px[y*p.w+x] = [3]float64{float64(p.r[i]), float64(p.g[i]), float64(p.b[i])}
		}
	}
	return m
}

type pair struct{ sw, sh, ow, oh int }

func TestOracle(t *testing.T) {
	sizes := []pair{{33, 21, 33, 21}, {40, 30, 60, 45}, {37, 29, 74, 58}, {24, 24, 41, 47}, {50, 20, 65, 22}}
	worst := 0.0
	var flips int
	total := 0
	for _, kind := range []string{"noise", "edges", "gradient", "black", "white"} {
		for _, sz := range sizes {
			for _, sharp := range []float64{-1, 0, 0.2, 1.5} {
				p := testImage(kind, sz.sw, sz.sh, 7)
				want := oracle(p.to64(), sz.ow, sz.oh, math.Exp2(-sharp), sharp >= 0)
				got := &img64{sz.ow, sz.oh, make([][3]float64, sz.ow*sz.oh)}
				run(p, sz.ow, sz.oh, float32(sharp), func(y int, r, g, b, _ []float32) {
					for x := 0; x < sz.ow; x++ {
						got.px[y*sz.ow+x] = [3]float64{float64(r[x]), float64(g[x]), float64(b[x])}
					}
				})
				for i := range want.px {
					for q := 0; q < 3; q++ {
						d := math.Abs(got.px[i][q] - want.px[i][q])
						total++
						if d > ErrorBound {
							flips++
							if flips <= 5 {
								t.Logf("%s %v sharp=%v px %d ch %d: got %v want %v", kind, sz, sharp, i, q, got.px[i][q], want.px[i][q])
							}
						} else if d > worst {
							worst = d
						}
					}
				}
			}
		}
	}
	t.Logf("max in-bound error %.3g over %d samples; %d outside %g", worst, total, flips, ErrorBound)
	if flips != 0 {
		t.Fatalf("%d samples exceed the stated error bound %g", flips, ErrorBound)
	}
}
