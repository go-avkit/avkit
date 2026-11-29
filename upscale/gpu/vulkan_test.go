package gpu

import (
	"bytes"
	"errors"
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/go-gfx/vulkan"
)

// TestShaderCompiles needs no device: the WGSL must parse, check and emit to
// SPIR-V (with and without the RTE mode) on every platform.
func TestShaderCompiles(t *testing.T) {
	var n [2]int
	for i, rte := range []bool{false, true} {
		w, err := spirvOf(wgslSource, "easu", "rcas", rte)
		if err != nil {
			t.Fatalf("rte %v: %v", rte, err)
		}
		if len(w) < 100 || w[0] != 0x07230203 {
			t.Fatalf("rte %v: %d words, magic %#x", rte, len(w), w[0])
		}
		n[i] = len(w)
	}
	if n[1] <= n[0] {
		t.Errorf("the RTE module (%d words) should add its capability and modes to the plain one (%d)", n[1], n[0])
	}
}

func TestShaderErrors(t *testing.T) {
	for name, src := range map[string]string{
		"syntax":  "fn (",
		"type":    "@compute @workgroup_size(1) fn easu() { let x: u32 = 1.5; }",
		"missing": "@compute @workgroup_size(1) fn other() {}",
	} {
		if _, err := spirvOf(src, "easu", "rcas", false); err == nil {
			t.Errorf("%s: no error", name)
		}
	}
}

func TestFirst(t *testing.T) {
	var ran []int
	step := func(i int, err error) func() error {
		return func() error { ran = append(ran, i); return err }
	}
	bad := errors.New("bad")
	if err := first(step(1, nil), step(2, bad), step(3, nil)); err != bad || !slices.Equal(ran, []int{1, 2}) {
		t.Errorf("first: %v after %v, want bad after [1 2]", err, ran)
	}
	ran = nil
	if err := first(step(1, nil), step(2, nil)); err != nil || !slices.Equal(ran, []int{1, 2}) {
		t.Errorf("first all ok: %v after %v", err, ran)
	}
	if err := first(); err != nil {
		t.Errorf("first of nothing: %v", err)
	}
}

func TestKeep(t *testing.T) {
	v := 1
	if err := keep(&v, 2, errors.New("x")); err == nil || v != 1 {
		t.Errorf("keep with an error stored %d (err %v)", v, err)
	}
	if err := keep(&v, 2, nil); err != nil || v != 2 {
		t.Errorf("keep without an error: %d, %v", v, err)
	}
}

func TestUnitTable(t *testing.T) {
	f := floatsOf(unitTable())
	if len(f) != 256 || f[0] != 0 || f[255] != 1 || f[51] != float32(51)/255 {
		t.Errorf("table: %d entries, %v %v %v", len(f), f[0], f[255], f[51])
	}
}

// TestRealOpenWithoutVulkan: where there is no Vulkan loader or device the
// open fails with an error, and nothing is left open.
func TestRealOpenWithoutVulkan(t *testing.T) {
	d, err := realOpen()
	if err == nil {
		d.Close()
		t.Skip("SKIPPED: a Vulkan device is here, the failure path cannot be seen")
	}
	if d != nil {
		t.Errorf("realOpen failed (%v) but returned a device", err)
	}
}

// ---- a fake device ----

var errInjected = errors.New("injected")

// fakeVK records every call and fails the failAt-th (1-based, 0 never).
type fakeVK struct {
	ops, failAt int
	live        int // objects made and not closed
	log         []string
	waitDone    bool
	rte         bool
	closed      bool
	bufs        []*fakeObj
	shaders     [][]uint32
}

type fakeObj struct {
	f      *fakeVK
	kind   string
	closed bool
	data   []byte
	usage  vulkan.BufferUsage
	entry  string
	binds  map[uint32]*fakeObj
}

func (o *fakeObj) Close() {
	if !o.closed {
		o.closed = true
		o.f.live--
	}
}
func (o *fakeObj) Bytes() []byte { return o.data }
func (o *fakeObj) Wait(d time.Duration) (bool, error) {
	if err := o.f.step("wait"); err != nil {
		return false, err
	}
	return o.f.waitDone, nil
}

func (f *fakeVK) step(what string) error {
	f.ops++
	f.log = append(f.log, what)
	if f.ops == f.failAt {
		return fmt.Errorf("%s: %w", what, errInjected)
	}
	return nil
}

func (f *fakeVK) make(kind string, size int, u vulkan.BufferUsage) *fakeObj {
	o := &fakeObj{f: f, kind: kind, usage: u, binds: map[uint32]*fakeObj{}}
	if size > 0 {
		o.data = make([]byte, size)
	}
	f.live++
	return o
}

func (f *fakeVK) buffer(kind string, size uint64, u vulkan.BufferUsage) (vkBuf, error) {
	if err := f.step(kind); err != nil {
		return nil, err
	}
	o := f.make(kind, int(size), u)
	f.bufs = append(f.bufs, o)
	return o, nil
}

func (f *fakeVK) NewBuffer(n uint64, u vulkan.BufferUsage) (vkBuf, error) {
	return f.buffer("buffer", n, u)
}
func (f *fakeVK) NewDeviceBuffer(n uint64, u vulkan.BufferUsage) (vkBuf, error) {
	return f.buffer("device buffer", n, u)
}
func (f *fakeVK) NewReadbackBuffer(n uint64, u vulkan.BufferUsage) (vkBuf, error) {
	return f.buffer("readback buffer", n, u)
}
func (f *fakeVK) NewShader(w []uint32) (closer, error) {
	if err := f.step("shader"); err != nil {
		return nil, err
	}
	f.shaders = append(f.shaders, w)
	return f.make("shader", 0, 0), nil
}
func (f *fakeVK) NewComputePipeline(sh closer, entry string, binds []vulkan.Binding) (closer, error) {
	if err := f.step("pipeline " + entry); err != nil {
		return nil, err
	}
	if sh.(*fakeObj).kind != "shader" {
		return nil, errors.New("pipeline made from a " + sh.(*fakeObj).kind)
	}
	f.log = append(f.log, fmt.Sprint(binds))
	o := f.make("pipeline", 0, 0)
	o.entry = entry
	return o, nil
}
func (f *fakeVK) Bind(p closer, binding uint32, b vkBuf) error {
	if err := f.step("bind"); err != nil {
		return err
	}
	p.(*fakeObj).binds[binding] = b.(*fakeObj)
	return nil
}
func (f *fakeVK) NewCommandBuffer() (closer, error) {
	if err := f.step("command buffer"); err != nil {
		return nil, err
	}
	return f.make("command", 0, 0), nil
}
func (f *fakeVK) Begin(c closer) error { return f.step("begin") }
func (f *fakeVK) Dispatch(c, p closer, x, y, z uint32) error {
	return f.step(fmt.Sprintf("dispatch %s %d %d %d", p.(*fakeObj).entry, x, y, z))
}
func (f *fakeVK) Barrier(c closer) error { return f.step("barrier") }
func (f *fakeVK) End(c closer) error     { return f.step("end") }
func (f *fakeVK) Submit(c closer) (vkFence, error) {
	if err := f.step("submit"); err != nil {
		return nil, err
	}
	return f.make("fence", 0, 0), nil
}
func (f *fakeVK) Name() string { return "fake" }
func (f *fakeVK) RTE() bool    { return f.rte }
func (f *fakeVK) Close()       { f.closed = true }

func (f *fakeVK) open() (vkDev, error) {
	if err := f.step("open"); err != nil {
		return nil, err
	}
	return f, nil
}

func (f *fakeVK) count(what string) (n int) {
	for _, l := range f.log {
		if l == what {
			n++
		}
	}
	return
}

func TestVulkanSequence(t *testing.T) {
	f := &fakeVK{waitDone: true, rte: true}
	be, err := openVulkanWith(f.open)
	if err != nil {
		t.Fatal(err)
	}
	b := be.(*vulkanBackend)
	if b.name() != "fake" {
		t.Errorf("name %q", b.name())
	}
	// the module was built for a device with RTE: longer than without
	plain, _ := spirvOf(wgslSource, "easu", "rcas", false)
	if len(f.shaders) != 1 || len(f.shaders[0]) <= len(plain) {
		t.Errorf("shader of %d words (plain is %d): RTE not passed on", len(f.shaders[0]), len(plain))
	}
	if f.count("pipeline easu") != 1 || f.count("pipeline rcas") != 1 {
		t.Errorf("pipelines: %v", f.log)
	}
	if want := fmt.Sprint(bindings); f.count(want) != 2 {
		t.Errorf("bindings %s used %d times, want 2", want, f.count(want))
	}
	lut := f.bufs[0]
	if lut.usage != vulkan.UsageStorage || len(lut.data) != 1024 || !bytes.Equal(lut.data, unitTable()) {
		t.Errorf("table buffer: usage %v, %d bytes", lut.usage, len(lut.data))
	}

	if err := b.setup(1280, 720, 1920, 1080, false); err != nil {
		t.Fatal(err)
	}
	// source, EASU result, output, parameters, phase table, in setup's order
	wantSizes := []int{4 * 1280 * 720, 16 * 1920 * 1080, 4 * 1920 * 1080, 48, 8 * (1920 + 1080)}
	if len(f.bufs) != 1+len(wantSizes) {
		t.Fatalf("%d buffers made", len(f.bufs))
	}
	for i, want := range wantSizes {
		if got := len(f.bufs[1+i].data); got != want {
			t.Errorf("buffer %d (%s): %d bytes, want %d", i, f.bufs[1+i].kind, got, want)
		}
	}
	if !bytes.Equal(b.phB.Bytes(), floatBytes(phaseTable(1280, 720, 1920, 1080))) {
		t.Error("phase table not filled")
	}
	if len(b.src()) != 4*1280*720 || len(b.out()) != 4*1920*1080 {
		t.Errorf("src %d, out %d bytes", len(b.src()), len(b.out()))
	}
	if b.parB.(*fakeObj).usage != vulkan.UsageUniform || b.midB.(*fakeObj).usage != vulkan.UsageStorage {
		t.Errorf("usages: params %v, mid %v", b.parB.(*fakeObj).usage, b.midB.(*fakeObj).usage)
	}
	for _, p := range []closer{b.easu, b.rcas} {
		bound := p.(*fakeObj).binds
		for i, want := range []vkBuf{b.srcB, b.midB, b.outB, b.parB, b.lutB, b.phB} {
			if bound[uint32(i)] != want {
				t.Errorf("%s binding %d is not the %d-th buffer", p.(*fakeObj).entry, i, i)
			}
		}
	}

	f.log = nil
	p := params{SW: 1280, SH: 720, OW: 1920, OH: 1080, K: 0.5}
	if err := b.run(&p); err != nil {
		t.Fatal(err)
	}
	want := []string{"command buffer", "begin", "dispatch easu 240 135 1", "barrier", "dispatch rcas 240 135 1", "end", "submit", "wait"}
	if !slices.Equal(f.log, want) {
		t.Errorf("run: %v, want %v", f.log, want)
	}
	if !bytes.Equal(b.parB.Bytes(), paramBytes(&p)) {
		t.Errorf("params not copied: % x", b.parB.Bytes())
	}
	// a geometry that is not a multiple of the workgroup rounds up
	b.ow, b.oh = 17, 9
	f.log = nil
	if err := b.run(&p); err != nil || f.log[2] != "dispatch easu 3 2 1" {
		t.Errorf("rounding up: %v, %v", f.log, err)
	}

	// a new geometry releases the old buffers
	live := f.live
	if err := b.setup(40, 30, 60, 45, true); err != nil {
		t.Fatal(err)
	}
	if f.live != live || len(b.out()) != 16*60*45 {
		t.Errorf("setup again: live %d (was %d), out %d bytes", f.live, live, len(b.out()))
	}
	b.close()
	if f.live != 0 || !f.closed {
		t.Errorf("after close: %d objects alive, device closed %v", f.live, f.closed)
	}
}

func TestVulkanWaitTimesOut(t *testing.T) {
	f := &fakeVK{waitDone: false}
	be, err := openVulkanWith(f.open)
	if err != nil {
		t.Fatal(err)
	}
	b := be.(*vulkanBackend)
	defer b.close()
	if err := b.setup(8, 8, 8, 8, false); err != nil {
		t.Fatal(err)
	}
	if err := b.run(&params{}); err == nil {
		t.Fatal("a frame the fence did not report done was accepted")
	}
	if f.live != 9 { // table, shader, 2 pipelines, 5 buffers: no command buffer or fence left
		t.Errorf("live objects after a timed-out frame: %d, want 9", f.live)
	}
}

// TestVulkanFailsCleanly fails each operation of open, setup, run in turn: the
// error comes back, and once the backend is closed nothing is left alive.
func TestVulkanFailsCleanly(t *testing.T) {
	seq := func(f *fakeVK) error {
		be, err := openVulkanWith(f.open)
		if err == nil {
			b := be.(*vulkanBackend)
			err = first(
				func() error { return b.setup(20, 10, 30, 15, false) },
				func() error { return b.run(&params{}) },
			)
			b.close()
		}
		return err
	}
	probe := &fakeVK{waitDone: true}
	if err := seq(probe); err != nil {
		t.Fatal(err)
	}
	if probe.live != 0 {
		t.Fatalf("a clean run leaves %d objects", probe.live)
	}
	for n := 1; n <= probe.ops; n++ {
		f := &fakeVK{waitDone: true, failAt: n}
		err := seq(f)
		if !errors.Is(err, errInjected) {
			t.Errorf("failing operation %d (%s): error %v", n, f.log[n-1], err)
		}
		if n == 1 && !errors.Is(err, ErrUnsupported) {
			t.Errorf("a device that does not open is ErrUnsupported, got %v", err)
		}
		if n > 1 && errors.Is(err, ErrUnsupported) {
			t.Errorf("operation %d (%s) failed after the device opened: not ErrUnsupported", n, f.log[n-1])
		}
		if f.live != 0 {
			t.Errorf("failing operation %d (%s): %d objects left alive", n, f.log[n-1], f.live)
		}
		if n > 1 && !f.closed {
			t.Errorf("failing operation %d: device not closed", n)
		}
	}
}

// TestVulkanCompileFailure: a shader that does not compile closes the device.
func TestVulkanCompileFailure(t *testing.T) {
	f := &fakeVK{}
	b := &vulkanBackend{dev: f}
	if err := b.compile("fn (", "easu", "rcas"); err == nil || f.ops != 0 {
		t.Errorf("compile of bad source: %v after %d device calls", err, f.ops)
	}
}
