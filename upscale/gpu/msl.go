package gpu

// mslSource is FSR 1.0 EASU and RCAS (ffx_fsr1.h, 32-bit float path,
// Copyright (c) 2021 Advanced Micro Devices, Inc., MIT licence, see
// upscale/LICENSE-FSR1.txt) as two Metal compute kernels. It is the same
// arithmetic as upscale/easu.go and upscale/rcas.go, including the integer
// approximations of rcp and rsqrt, which are part of the definition.
//
// Fast math is switched off for the file: the bit tricks and the ordering of
// the operations are the definition. RCAS never relies on a NaN being ignored
// (the reference does, where a ring pixel is 0 or 1): the two ratios that are
// NaN there are replaced by "no candidate", which is the same value and
// survives a compiler that assumes there is no NaN.
const mslSource = `
#include <metal_stdlib>
using namespace metal;

#pragma METAL fp math_mode(safe)
#pragma METAL fp contract(off)

struct P {
	uint sw, sh, ow, oh;
	float sx, ox, sy, oy;
	float k;
	uint rcas, mode, pad;
};

inline float rcpLo(float a)  { return as_type<float>(0x7ef07ebbu - as_type<uint>(a)); }
inline float rsqLo(float a)  { return as_type<float>(0x5f347d74u - (as_type<uint>(a) >> 1)); }
inline float rcpMed(float a) { float b = as_type<float>(0x7ef19fffu - as_type<uint>(a)); return b * (-b * a + 2.0f); }
inline float sat(float a)    { return min(1.0f, max(0.0f, a)); }
inline float absf(float a)   { return as_type<float>(as_type<uint>(a) & 0x7fffffffu); }

inline float3 load(device const uint *s, constant P &p, int x, int y) {
	x = clamp(x, 0, int(p.sw) - 1);
	y = clamp(y, 0, int(p.sh) - 1);
	uint v = s[uint(y) * p.sw + uint(x)];
	return float3(float(v & 255u), float((v >> 8) & 255u), float((v >> 16) & 255u)) / 255.0f;
}

inline float luma(float3 c) { return c.z * 0.5f + (c.x * 0.5f + c.y); }

// easuSet returns the contributions (dirX, dirY, len) of one bilinear corner.
inline float3 easuSet(float w, float a, float b, float c, float d, float e) {
	float lenX = rcpLo(max(absf(d - c), absf(c - b)));
	float dx = d - b;
	lenX = sat(absf(dx) * lenX);
	lenX *= lenX;
	float lenY = rcpLo(max(absf(e - c), absf(c - a)));
	float dy = e - a;
	lenY = sat(absf(dy) * lenY);
	lenY *= lenY;
	return float3(dx * w, dy * w, lenX * w + lenY * w);
}

inline float easuTap(float offx, float offy, float dirx, float diry, float lx, float ly, float lob, float clp) {
	float vx = (offx * dirx + offy * diry) * lx;
	float vy = (offx * -diry + offy * dirx) * ly;
	float d2 = min(vx * vx + vy * vy, clp);
	float wB = 2.0f / 5.0f * d2 - 1.0f;
	float wA = lob * d2 - 1.0f;
	wB *= wB;
	wA *= wA;
	wB = 25.0f / 16.0f * wB - (25.0f / 16.0f - 1.0f);
	return wB * wA;
}

inline float3 clamp4(float3 v, float3 a, float3 b, float3 c, float3 d) {
	float3 lo = min(min(a, b), min(c, d)), hi = max(max(a, b), max(c, d));
	return min(max(v, lo), hi);
}

kernel void easu(device const uint *src [[buffer(0)]], device float4 *dst [[buffer(1)]],
                 constant P &p [[buffer(2)]], device const float *ph [[buffer(3)]],
                 uint2 id [[thread_position_in_grid]]) {
	if (id.x >= p.ow || id.y >= p.oh) return;
	// the position is a host table (phaseTable): floor and fraction, exact
	float fpx = ph[2 * id.x], ppx = ph[2 * id.x + 1];
	float fpy = ph[2 * (p.ow + id.y)], ppy = ph[2 * (p.ow + id.y) + 1];
	int fx = int(fpx), fy = int(fpy);

	// b c / e f g h / i j k l / n o
	float3 cB = load(src, p, fx, fy - 1),     cC = load(src, p, fx + 1, fy - 1);
	float3 cE = load(src, p, fx - 1, fy),     cF = load(src, p, fx, fy);
	float3 cG = load(src, p, fx + 1, fy),     cH = load(src, p, fx + 2, fy);
	float3 cI = load(src, p, fx - 1, fy + 1), cJ = load(src, p, fx, fy + 1);
	float3 cK = load(src, p, fx + 1, fy + 1), cL = load(src, p, fx + 2, fy + 1);
	float3 cN = load(src, p, fx, fy + 2),     cO = load(src, p, fx + 1, fy + 2);
	float lB = luma(cB), lC = luma(cC), lE = luma(cE), lF = luma(cF), lG = luma(cG), lH = luma(cH);
	float lI = luma(cI), lJ = luma(cJ), lK = luma(cK), lL = luma(cL), lN = luma(cN), lO = luma(cO);

	float3 s = easuSet((1.0f - ppx) * (1.0f - ppy), lB, lE, lF, lG, lJ);
	s += easuSet(ppx * (1.0f - ppy), lC, lF, lG, lH, lK);
	s += easuSet((1.0f - ppx) * ppy, lF, lI, lJ, lK, lN);
	s += easuSet(ppx * ppy, lG, lJ, lK, lL, lO);
	float dirX = s.x, dirY = s.y, ln = s.z;

	float dirR = dirX * dirX + dirY * dirY;
	if (dirR < 1.0f / 32768.0f) {
		dirR = 1.0f;
		dirX = 1.0f;
	} else {
		dirR = rsqLo(dirR);
	}
	dirX *= dirR;
	dirY *= dirR;
	ln *= 0.5f;
	ln *= ln;
	float stretch = (dirX * dirX + dirY * dirY) * rcpLo(max(absf(dirX), absf(dirY)));
	float lx = 1.0f + (stretch - 1.0f) * ln;
	float ly = 1.0f + -0.5f * ln;
	float lob = 0.5f + ((1.0f / 4.0f - 0.04f) - 0.5f) * ln;
	float clp = rcpLo(lob);

	// The reference's accumulation order: b c i j f e k l h g o n.
	float3 a = float3(0.0f);
	float aw = 0.0f;
	float w;
	w = easuTap(0.0f - ppx, -1.0f - ppy, dirX, dirY, lx, ly, lob, clp); a += cB * w; aw += w;
	w = easuTap(1.0f - ppx, -1.0f - ppy, dirX, dirY, lx, ly, lob, clp); a += cC * w; aw += w;
	w = easuTap(-1.0f - ppx, 1.0f - ppy, dirX, dirY, lx, ly, lob, clp); a += cI * w; aw += w;
	w = easuTap(0.0f - ppx, 1.0f - ppy, dirX, dirY, lx, ly, lob, clp);  a += cJ * w; aw += w;
	w = easuTap(0.0f - ppx, 0.0f - ppy, dirX, dirY, lx, ly, lob, clp);  a += cF * w; aw += w;
	w = easuTap(-1.0f - ppx, 0.0f - ppy, dirX, dirY, lx, ly, lob, clp); a += cE * w; aw += w;
	w = easuTap(1.0f - ppx, 1.0f - ppy, dirX, dirY, lx, ly, lob, clp);  a += cK * w; aw += w;
	w = easuTap(2.0f - ppx, 1.0f - ppy, dirX, dirY, lx, ly, lob, clp);  a += cL * w; aw += w;
	w = easuTap(2.0f - ppx, 0.0f - ppy, dirX, dirY, lx, ly, lob, clp);  a += cH * w; aw += w;
	w = easuTap(1.0f - ppx, 0.0f - ppy, dirX, dirY, lx, ly, lob, clp);  a += cG * w; aw += w;
	w = easuTap(1.0f - ppx, 2.0f - ppy, dirX, dirY, lx, ly, lob, clp);  a += cO * w; aw += w;
	w = easuTap(0.0f - ppx, 2.0f - ppy, dirX, dirY, lx, ly, lob, clp);  a += cN * w; aw += w;
	float3 res = clamp4(a * (1.0f / aw), cF, cG, cJ, cK);
	dst[id.y * p.ow + id.x] = float4(res, 0.0f);
}

// lobeOf is the RCAS lobe candidate of one channel; a ratio the reference
// leaves NaN (and then ignores) is no candidate.
inline float lobeOf(float b, float d, float e, float f, float h) {
	float mn4 = min(min(b, d), min(f, h)), mx4 = max(max(b, d), max(f, h));
	float hitMin = min(mn4, e) * (1.0f / (4.0f * mx4));
	float hitMax = (1.0f - max(mx4, e)) * (1.0f / (4.0f * mn4 - 4.0f));
	float cMin = mx4 > 0.0f ? -hitMin : -1.0e30f;
	float cMax = mn4 < 1.0f ? hitMax : -1.0e30f;
	return max(cMin, cMax);
}

inline uint q8(float v) {
	if (!(v > 0.0f)) return 0u;
	return uint(min(v * 255.0f + 0.5f, 255.0f));
}

kernel void rcas(device const float4 *src [[buffer(0)]], device uint *dst [[buffer(1)]],
                 constant P &p [[buffer(2)]], uint2 id [[thread_position_in_grid]]) {
	if (id.x >= p.ow || id.y >= p.oh) return;
	uint x = id.x, y = id.y;
	uint xl = x > 0 ? x - 1 : 0, xr = min(x + 1, p.ow - 1);
	uint yu = y > 0 ? y - 1 : 0, yd = min(y + 1, p.oh - 1);
	float3 e = src[y * p.ow + x].xyz;
	float3 o = e;
	if (p.rcas != 0) {
		float3 b = src[yu * p.ow + x].xyz, d = src[y * p.ow + xl].xyz;
		float3 f = src[y * p.ow + xr].xyz, h = src[yd * p.ow + x].xyz;
		float lr = lobeOf(b.x, d.x, e.x, f.x, h.x);
		float lg = lobeOf(b.y, d.y, e.y, f.y, h.y);
		float lb = lobeOf(b.z, d.z, e.z, f.z, h.z);
		float lobe = max(-(0.25f - 1.0f / 16.0f), min(max(max(lr, lg), lb), 0.0f)) * p.k;
		float rcp = rcpMed(4.0f * lobe + 1.0f);
		o = (lobe * b + lobe * d + lobe * h + lobe * f + e) * rcp;
	}
	uint i = y * p.ow + x;
	if (p.mode == 0) {
		dst[i] = q8(o.x) | (q8(o.y) << 8) | (q8(o.z) << 16) | (255u << 24);
	} else {
		dst[4 * i] = as_type<uint>(o.x);
		dst[4 * i + 1] = as_type<uint>(o.y);
		dst[4 * i + 2] = as_type<uint>(o.z);
		dst[4 * i + 3] = 0;
	}
}
`
