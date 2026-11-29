package gpu

// wgslSource is FSR 1.0 EASU and RCAS (ffx_fsr1.h, 32-bit float path,
// Copyright (c) 2021 Advanced Micro Devices, Inc., MIT licence, see
// upscale/LICENSE-FSR1.txt) as two WGSL compute entry points, the same
// arithmetic as mslSource, compiled to SPIR-V by go-gfx/wgsl/spirv. The
// emitter marks every float operation NoContraction, so a driver cannot fuse
// or reassociate what the port orders by hand.
//
// The 8-bit samples are converted by a table of the 256 values float32(i)/255
// (binding 4), filled on the host: a GPU's float division is not correctly
// rounded (Vulkan allows 2.5 ulp), and EASU turns one ulp of a luma into a
// visible difference where two lumas are nearly equal.
//
// The sample position of each output column and row is a host table (binding
// 5, phaseTable): its floor and fraction are computed in integers, exactly.
//
// All six buffers are declared for both entry points (the pipelines bind the
// same six), and the only subset constructs used are the ones docs/SPIRV.md
// of go-gfx/wgsl lists: no local arrays, no vector comparisons, no pointers.
const wgslSource = `
struct P {
	sw: u32, sh: u32, ow: u32, oh: u32,
	sx: f32, ox: f32, sy: f32, oy: f32,
	k: f32,
	rcas: u32, mode: u32, pad: u32,
}

@group(0) @binding(0) var<storage, read> src: array<u32>;
@group(0) @binding(1) var<storage, read_write> mid: array<vec4<f32>>;
@group(0) @binding(2) var<storage, read_write> dst: array<u32>;
@group(0) @binding(3) var<uniform> p: P;
@group(0) @binding(4) var<storage, read> lut: array<f32>;
@group(0) @binding(5) var<storage, read> ph: array<f32>;

fn rcpLo(a: f32) -> f32 { return bitcast<f32>(0x7ef07ebbu - bitcast<u32>(a)); }
fn rsqLo(a: f32) -> f32 { return bitcast<f32>(0x5f347d74u - (bitcast<u32>(a) >> 1u)); }
fn rcpMed(a: f32) -> f32 {
	let b = bitcast<f32>(0x7ef19fffu - bitcast<u32>(a));
	return b * (-b * a + 2.0);
}
fn sat(a: f32) -> f32 { return min(1.0, max(0.0, a)); }

fn load(x: i32, y: i32) -> vec3<f32> {
	let cx = clamp(x, 0, i32(p.sw) - 1);
	let cy = clamp(y, 0, i32(p.sh) - 1);
	let v = src[u32(cy) * p.sw + u32(cx)];
	return vec3<f32>(lut[v & 255u], lut[(v >> 8u) & 255u], lut[(v >> 16u) & 255u]);
}

fn luma(c: vec3<f32>) -> f32 { return c.z * 0.5 + (c.x * 0.5 + c.y); }

// easuSet returns the contributions (dirX, dirY, len) of one bilinear corner.
fn easuSet(w: f32, a: f32, b: f32, c: f32, d: f32, e: f32) -> vec3<f32> {
	var lenX = rcpLo(max(abs(d - c), abs(c - b)));
	let dx = d - b;
	lenX = sat(abs(dx) * lenX);
	lenX = lenX * lenX;
	var lenY = rcpLo(max(abs(e - c), abs(c - a)));
	let dy = e - a;
	lenY = sat(abs(dy) * lenY);
	lenY = lenY * lenY;
	return vec3<f32>(dx * w, dy * w, lenX * w + lenY * w);
}

fn easuTap(offx: f32, offy: f32, dirx: f32, diry: f32, lx: f32, ly: f32, lob: f32, clp: f32) -> f32 {
	let vx = (offx * dirx + offy * diry) * lx;
	let vy = (offx * -diry + offy * dirx) * ly;
	let d2 = min(vx * vx + vy * vy, clp);
	var wB = 2.0 / 5.0 * d2 - 1.0;
	var wA = lob * d2 - 1.0;
	wB = wB * wB;
	wA = wA * wA;
	wB = 25.0 / 16.0 * wB - (25.0 / 16.0 - 1.0);
	return wB * wA;
}

fn lo4(a: f32, b: f32, c: f32, d: f32) -> f32 { return min(min(a, b), min(c, d)); }
fn hi4(a: f32, b: f32, c: f32, d: f32) -> f32 { return max(max(a, b), max(c, d)); }

@compute @workgroup_size(8, 8, 1)
fn easu(@builtin(global_invocation_id) id: vec3<u32>) {
	if (id.x >= p.ow || id.y >= p.oh) { return; }
	let fpx = ph[2u * id.x];
	let ppx = ph[2u * id.x + 1u];
	let fpy = ph[2u * (p.ow + id.y)];
	let ppy = ph[2u * (p.ow + id.y) + 1u];
	let fx = i32(fpx);
	let fy = i32(fpy);

	// b c / e f g h / i j k l / n o
	let cB = load(fx, fy - 1);
	let cC = load(fx + 1, fy - 1);
	let cE = load(fx - 1, fy);
	let cF = load(fx, fy);
	let cG = load(fx + 1, fy);
	let cH = load(fx + 2, fy);
	let cI = load(fx - 1, fy + 1);
	let cJ = load(fx, fy + 1);
	let cK = load(fx + 1, fy + 1);
	let cL = load(fx + 2, fy + 1);
	let cN = load(fx, fy + 2);
	let cO = load(fx + 1, fy + 2);
	let lB = luma(cB);
	let lC = luma(cC);
	let lE = luma(cE);
	let lF = luma(cF);
	let lG = luma(cG);
	let lH = luma(cH);
	let lI = luma(cI);
	let lJ = luma(cJ);
	let lK = luma(cK);
	let lL = luma(cL);
	let lN = luma(cN);
	let lO = luma(cO);

	let s0 = easuSet((1.0 - ppx) * (1.0 - ppy), lB, lE, lF, lG, lJ);
	let s1 = easuSet(ppx * (1.0 - ppy), lC, lF, lG, lH, lK);
	let s2 = easuSet((1.0 - ppx) * ppy, lF, lI, lJ, lK, lN);
	let s3 = easuSet(ppx * ppy, lG, lJ, lK, lL, lO);
	var dirX = s0.x + s1.x + s2.x + s3.x;
	var dirY = s0.y + s1.y + s2.y + s3.y;
	var ln = s0.z + s1.z + s2.z + s3.z;

	var dirR = dirX * dirX + dirY * dirY;
	if (dirR < 1.0 / 32768.0) {
		dirR = 1.0;
		dirX = 1.0;
	} else {
		dirR = rsqLo(dirR);
	}
	dirX = dirX * dirR;
	dirY = dirY * dirR;
	ln = ln * 0.5;
	ln = ln * ln;
	let stretch = (dirX * dirX + dirY * dirY) * rcpLo(max(abs(dirX), abs(dirY)));
	let lx = 1.0 + (stretch - 1.0) * ln;
	let ly = 1.0 + -0.5 * ln;
	let lob = 0.5 + ((1.0 / 4.0 - 0.04) - 0.5) * ln;
	let clp = rcpLo(lob);

	// The reference's accumulation order: b c i j f e k l h g o n.
	var a = vec3<f32>(0.0, 0.0, 0.0);
	var aw = 0.0;
	var w = easuTap(0.0 - ppx, -1.0 - ppy, dirX, dirY, lx, ly, lob, clp);
	a = a + cB * w; aw = aw + w;
	w = easuTap(1.0 - ppx, -1.0 - ppy, dirX, dirY, lx, ly, lob, clp);
	a = a + cC * w; aw = aw + w;
	w = easuTap(-1.0 - ppx, 1.0 - ppy, dirX, dirY, lx, ly, lob, clp);
	a = a + cI * w; aw = aw + w;
	w = easuTap(0.0 - ppx, 1.0 - ppy, dirX, dirY, lx, ly, lob, clp);
	a = a + cJ * w; aw = aw + w;
	w = easuTap(0.0 - ppx, 0.0 - ppy, dirX, dirY, lx, ly, lob, clp);
	a = a + cF * w; aw = aw + w;
	w = easuTap(-1.0 - ppx, 0.0 - ppy, dirX, dirY, lx, ly, lob, clp);
	a = a + cE * w; aw = aw + w;
	w = easuTap(1.0 - ppx, 1.0 - ppy, dirX, dirY, lx, ly, lob, clp);
	a = a + cK * w; aw = aw + w;
	w = easuTap(2.0 - ppx, 1.0 - ppy, dirX, dirY, lx, ly, lob, clp);
	a = a + cL * w; aw = aw + w;
	w = easuTap(2.0 - ppx, 0.0 - ppy, dirX, dirY, lx, ly, lob, clp);
	a = a + cH * w; aw = aw + w;
	w = easuTap(1.0 - ppx, 0.0 - ppy, dirX, dirY, lx, ly, lob, clp);
	a = a + cG * w; aw = aw + w;
	w = easuTap(1.0 - ppx, 2.0 - ppy, dirX, dirY, lx, ly, lob, clp);
	a = a + cO * w; aw = aw + w;
	w = easuTap(0.0 - ppx, 2.0 - ppy, dirX, dirY, lx, ly, lob, clp);
	a = a + cN * w; aw = aw + w;
	let iw = 1.0 / aw;
	let rx = min(max(a.x * iw, lo4(cF.x, cG.x, cJ.x, cK.x)), hi4(cF.x, cG.x, cJ.x, cK.x));
	let ry = min(max(a.y * iw, lo4(cF.y, cG.y, cJ.y, cK.y)), hi4(cF.y, cG.y, cJ.y, cK.y));
	let rz = min(max(a.z * iw, lo4(cF.z, cG.z, cJ.z, cK.z)), hi4(cF.z, cG.z, cJ.z, cK.z));
	mid[id.y * p.ow + id.x] = vec4<f32>(rx, ry, rz, 0.0);
}

// lobeOf is the RCAS lobe candidate of one channel; a ratio the reference
// leaves NaN (and then ignores) is no candidate.
fn lobeOf(b: f32, d: f32, e: f32, f: f32, h: f32) -> f32 {
	let mn4 = lo4(b, d, f, h);
	let mx4 = hi4(b, d, f, h);
	let hitMin = min(mn4, e) * (1.0 / (4.0 * mx4));
	let hitMax = (1.0 - max(mx4, e)) * (1.0 / (4.0 * mn4 - 4.0));
	let cMin = select(-1.0e30, -hitMin, mx4 > 0.0);
	let cMax = select(-1.0e30, hitMax, mn4 < 1.0);
	return max(cMin, cMax);
}

fn q8(v: f32) -> u32 {
	if (!(v > 0.0)) { return 0u; }
	return u32(min(v * 255.0 + 0.5, 255.0));
}

@compute @workgroup_size(8, 8, 1)
fn rcas(@builtin(global_invocation_id) id: vec3<u32>) {
	if (id.x >= p.ow || id.y >= p.oh) { return; }
	let x = id.x;
	let y = id.y;
	let xl = select(0u, x - 1u, x > 0u);
	let xr = min(x + 1u, p.ow - 1u);
	let yu = select(0u, y - 1u, y > 0u);
	let yd = min(y + 1u, p.oh - 1u);
	let e = mid[y * p.ow + x].xyz;
	var o = e;
	if (p.rcas != 0u) {
		let b = mid[yu * p.ow + x].xyz;
		let d = mid[y * p.ow + xl].xyz;
		let f = mid[y * p.ow + xr].xyz;
		let h = mid[yd * p.ow + x].xyz;
		let lr = lobeOf(b.x, d.x, e.x, f.x, h.x);
		let lg = lobeOf(b.y, d.y, e.y, f.y, h.y);
		let lb = lobeOf(b.z, d.z, e.z, f.z, h.z);
		let lobe = max(-(0.25 - 1.0 / 16.0), min(max(max(lr, lg), lb), 0.0)) * p.k;
		let rcp = rcpMed(4.0 * lobe + 1.0);
		o = (lobe * b + lobe * d + lobe * h + lobe * f + e) * rcp;
	}
	let i = y * p.ow + x;
	if (p.mode == 0u) {
		dst[i] = q8(o.x) | (q8(o.y) << 8u) | (q8(o.z) << 16u) | (255u << 24u);
	} else {
		dst[4u * i] = bitcast<u32>(o.x);
		dst[4u * i + 1u] = bitcast<u32>(o.y);
		dst[4u * i + 2u] = bitcast<u32>(o.z);
		dst[4u * i + 3u] = 0u;
	}
}
`
