package gpu

import (
	"fmt"
	"time"

	"github.com/go-gfx/vulkan"
	"github.com/go-gfx/wgsl"
	"github.com/go-gfx/wgsl/spirv"
)

// frameTimeout bounds the wait for one frame's fence.
const frameTimeout = 30 * time.Second

// group is the workgroup edge of wgslSource (@workgroup_size(8, 8, 1)).
const group = 8

// spirvOf compiles the two entry points of src to one SPIR-V module.
func spirvOf(src, easu, rcas string, rte bool) (w []uint32, err error) {
	m, err := wgsl.Parse(src)
	if err == nil {
		info, errs := wgsl.Check(m)
		if len(errs) > 0 {
			err = fmt.Errorf("gpu: check WGSL: %w", errs)
		}
		if err == nil {
			w, err = spirv.Module(m, info, spirv.Options{RoundingModeRTE: rte}, easu, rcas)
		}
	}
	return w, err
}

// tag wraps err with sentinel, and leaves nil alone.
func tag(sentinel, err error) (out error) {
	if err != nil {
		out = fmt.Errorf("%w: %w", sentinel, err)
	}
	return out
}

// first runs the steps in order and stops at the first error.
func first(steps ...func() error) error {
	for _, s := range steps {
		if err := s(); err != nil {
			return err
		}
	}
	return nil
}

// keep stores v in *dst unless err is set: a failed constructor may return a
// typed nil, which must not become a non-nil interface to close later.
func keep[T any](dst *T, v T, err error) error {
	if err == nil {
		*dst = v
	}
	return err
}

// closer is a Vulkan object that can be released.
type closer interface{ Close() }

// vkBuf is a buffer; a device-local one has no bytes.
type vkBuf interface {
	closer
	Bytes() []byte
}

// vkFence is a submission to wait for.
type vkFence interface {
	closer
	Wait(time.Duration) (bool, error)
}

// vkDev is the part of go-gfx/vulkan the backend uses, so that the sequencing
// and the cleanup after each failure can be tested without a device. The real
// one is realDev (vulkan_real.go); objects are passed back to the device that
// made them.
type vkDev interface {
	NewBuffer(size uint64, u vulkan.BufferUsage) (vkBuf, error)
	NewDeviceBuffer(size uint64, u vulkan.BufferUsage) (vkBuf, error)
	NewReadbackBuffer(size uint64, u vulkan.BufferUsage) (vkBuf, error)
	NewShader(words []uint32) (closer, error)
	NewComputePipeline(sh closer, entry string, binds []vulkan.Binding) (closer, error)
	Bind(p closer, binding uint32, b vkBuf) error
	NewCommandBuffer() (closer, error)
	Begin(c closer) error
	Dispatch(c, p closer, x, y, z uint32) error
	Barrier(c closer) error
	End(c closer) error
	Submit(c closer) (vkFence, error)
	Name() string
	RTE() bool
	Close()
}

type vulkanBackend struct {
	dev        vkDev
	sh         closer
	easu, rcas closer
	srcB       vkBuf // host, written per frame
	midB       vkBuf // device-local, the EASU result
	outB       vkBuf // host-cached, read per frame
	parB       vkBuf // uniform, 48 bytes
	phB        vkBuf // phaseTable of the geometry
	lutB       vkBuf // float32(i)/255, kept for the scaler's life
	ow, oh     int
}

func openVulkan() (backend, error) { return openVulkanWith(realOpen) }

// openVulkanWith opens a device with open and builds the two pipelines.
func openVulkanWith(open func() (vkDev, error)) (backend, error) {
	var out backend
	dev, err := open()
	err = tag(ErrUnsupported, err)
	if err == nil {
		b := &vulkanBackend{dev: dev}
		if err = b.compile(wgslSource, "easu", "rcas"); err == nil {
			out = b
		} else {
			b.close()
		}
	}
	return out, err
}

// bindings is the layout of both pipelines: wgslSource declares five buffers.
var bindings = []vulkan.Binding{
	{Binding: 0, Kind: vulkan.StorageBuffer},
	{Binding: 1, Kind: vulkan.StorageBuffer},
	{Binding: 2, Kind: vulkan.StorageBuffer},
	{Binding: 3, Kind: vulkan.UniformBuffer},
	{Binding: 4, Kind: vulkan.StorageBuffer},
	{Binding: 5, Kind: vulkan.StorageBuffer},
}

func (b *vulkanBackend) compile(src, easu, rcas string) error {
	words, err := spirvOf(src, easu, rcas, b.dev.RTE())
	if err != nil {
		return err
	}
	pipe := func(dst *closer, entry string) func() error {
		return func() error {
			p, e := b.dev.NewComputePipeline(b.sh, entry, bindings)
			return keep(dst, p, e)
		}
	}
	return first(
		func() error { s, e := b.dev.NewShader(words); return keep(&b.sh, s, e) },
		pipe(&b.easu, easu),
		pipe(&b.rcas, rcas),
		b.buf(&b.lutB, b.dev.NewBuffer, 4*256, vulkan.UsageStorage),
		func() error { copy(b.lutB.Bytes(), unitTable()); return nil },
	)
}

// unitTable is float32(i)/255 for i in 0..255 as bytes, rounded by Go.
func unitTable() []byte {
	t := make([]float32, 256)
	for i := range t {
		t[i] = float32(i) / 255
	}
	return floatBytes(t)
}

func (b *vulkanBackend) name() string { return b.dev.Name() }

// buf is the step that allocates a buffer of size bytes into *dst.
func (b *vulkanBackend) buf(dst *vkBuf, mk func(uint64, vulkan.BufferUsage) (vkBuf, error), size int, u vulkan.BufferUsage) func() error {
	return func() error {
		v, e := mk(uint64(size), u)
		return keep(dst, v, e)
	}
}

func (b *vulkanBackend) release() {
	for _, buf := range []*vkBuf{&b.srcB, &b.midB, &b.outB, &b.parB, &b.phB} {
		if *buf != nil {
			(*buf).Close()
			*buf = nil
		}
	}
}

// bindAll binds the five buffers to both pipelines.
func (b *vulkanBackend) bindAll() error {
	var steps []func() error
	for _, p := range []closer{b.easu, b.rcas} {
		for i, buf := range []vkBuf{b.srcB, b.midB, b.outB, b.parB, b.lutB, b.phB} {
			steps = append(steps, func() error { return b.dev.Bind(p, uint32(i), buf) })
		}
	}
	return first(steps...)
}

func (b *vulkanBackend) setup(sw, sh, ow, oh int, floatOut bool) error {
	b.release()
	outPx := 4
	if floatOut {
		outPx = 16
	}
	err := first(
		b.buf(&b.srcB, b.dev.NewBuffer, 4*sw*sh, vulkan.UsageStorage),
		b.buf(&b.midB, b.dev.NewDeviceBuffer, 16*ow*oh, vulkan.UsageStorage),
		b.buf(&b.outB, b.dev.NewReadbackBuffer, outPx*ow*oh, vulkan.UsageStorage),
		b.buf(&b.parB, b.dev.NewBuffer, len(paramBytes(&params{})), vulkan.UsageUniform),
		b.buf(&b.phB, b.dev.NewBuffer, 8*(ow+oh), vulkan.UsageStorage),
		func() error { copy(b.phB.Bytes(), floatBytes(phaseTable(sw, sh, ow, oh))); return nil },
		b.bindAll,
	)
	if err == nil {
		b.ow, b.oh = ow, oh
	} else {
		b.release()
	}
	return err
}

func (b *vulkanBackend) src() []byte { return b.srcB.Bytes() }
func (b *vulkanBackend) out() []byte { return b.outB.Bytes() }

func (b *vulkanBackend) run(p *params) error {
	copy(b.parB.Bytes(), paramBytes(p))
	var cb closer
	var f vkFence
	defer func() {
		if cb != nil {
			cb.Close()
		}
		if f != nil {
			f.Close()
		}
	}()
	gx, gy := uint32((b.ow+group-1)/group), uint32((b.oh+group-1)/group)
	done := false
	err := first(
		func() error { c, e := b.dev.NewCommandBuffer(); return keep(&cb, c, e) },
		func() error { return b.dev.Begin(cb) },
		func() error { return b.dev.Dispatch(cb, b.easu, gx, gy, 1) },
		func() error { return b.dev.Barrier(cb) },
		func() error { return b.dev.Dispatch(cb, b.rcas, gx, gy, 1) },
		func() error { return b.dev.End(cb) },
		func() error { v, e := b.dev.Submit(cb); return keep(&f, v, e) },
		func() (e error) { done, e = f.Wait(frameTimeout); return },
	)
	if err == nil && !done {
		err = fmt.Errorf("gpu: frame not finished after %v", frameTimeout)
	}
	return err
}

func (b *vulkanBackend) close() {
	b.release()
	for _, c := range []closer{b.lutB, b.easu, b.rcas, b.sh} {
		if c != nil {
			c.Close()
		}
	}
	b.lutB, b.easu, b.rcas, b.sh = nil, nil, nil, nil
	b.dev.Close()
}
