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
func spirvOf(src, easu, rcas string, rte bool) ([]uint32, error) {
	m, err := wgsl.Parse(src)
	if err != nil {
		return nil, fmt.Errorf("gpu: parse WGSL: %w", err)
	}
	info, errs := wgsl.Check(m)
	if len(errs) > 0 {
		return nil, fmt.Errorf("gpu: check WGSL: %w", errs)
	}
	w, err := spirv.Module(m, info, spirv.Options{RoundingModeRTE: rte}, easu, rcas)
	if err != nil {
		return nil, fmt.Errorf("gpu: emit SPIR-V: %w", err)
	}
	return w, nil
}

type vulkanBackend struct {
	in         *vulkan.Instance
	dev        *vulkan.Device
	sh         *vulkan.Shader
	easu, rcas *vulkan.Pipeline
	srcB       *vulkan.Buffer // host, written per frame
	midB       *vulkan.Buffer // device-local, the EASU result
	outB       *vulkan.Buffer // host-cached, read per frame
	parB       *vulkan.Buffer // uniform, 48 bytes
	ow, oh     int
}

func openVulkan() (backend, error) {
	in, err := vulkan.Open(vulkan.Options{ApplicationName: "avkit"})
	if err != nil {
		return nil, fmt.Errorf("%w: %v", ErrUnsupported, err)
	}
	b := &vulkanBackend{in: in}
	pd, err := in.Pick(vulkan.Filter{})
	if err != nil {
		b.close()
		return nil, fmt.Errorf("%w: %v", ErrUnsupported, err)
	}
	if b.dev, err = pd.Open(); err != nil {
		b.close()
		return nil, fmt.Errorf("%w: %v", ErrUnsupported, err)
	}
	if err = b.compile(wgslSource, "easu", "rcas"); err != nil {
		b.close()
		return nil, err
	}
	return b, nil
}

func (b *vulkanBackend) compile(src, easu, rcas string) error {
	words, err := spirvOf(src, easu, rcas, b.dev.Info().RoundingModeRTEFloat32)
	if err != nil {
		return err
	}
	if b.sh, err = b.dev.NewShader(words); err != nil {
		return err
	}
	binds := []vulkan.Binding{
		{Binding: 0, Kind: vulkan.StorageBuffer},
		{Binding: 1, Kind: vulkan.StorageBuffer},
		{Binding: 2, Kind: vulkan.StorageBuffer},
		{Binding: 3, Kind: vulkan.UniformBuffer},
	}
	if b.easu, err = b.dev.NewComputePipeline(b.sh, easu, binds); err != nil {
		return err
	}
	b.rcas, err = b.dev.NewComputePipeline(b.sh, rcas, binds)
	return err
}

func (b *vulkanBackend) name() string {
	i := b.dev.Info()
	return fmt.Sprintf("vulkan: %s (%s)", i.Name, i.DriverName)
}

func (b *vulkanBackend) release() {
	for _, buf := range []*vulkan.Buffer{b.srcB, b.midB, b.outB, b.parB} {
		if buf != nil {
			buf.Close()
		}
	}
	b.srcB, b.midB, b.outB, b.parB = nil, nil, nil, nil
}

func (b *vulkanBackend) setup(sw, sh, ow, oh int, floatOut bool) error {
	b.release()
	outPx := 4
	if floatOut {
		outPx = 16
	}
	var err error
	if b.srcB, err = b.dev.NewBuffer(uint64(4*sw*sh), vulkan.UsageStorage); err != nil {
		return err
	}
	if b.midB, err = b.dev.NewDeviceBuffer(uint64(16*ow*oh), vulkan.UsageStorage); err != nil {
		b.release()
		return err
	}
	if b.outB, err = b.dev.NewReadbackBuffer(uint64(outPx*ow*oh), vulkan.UsageStorage); err != nil {
		b.release()
		return err
	}
	if b.parB, err = b.dev.NewBuffer(uint64(len(paramBytes(&params{}))), vulkan.UsageUniform); err != nil {
		b.release()
		return err
	}
	for _, p := range []*vulkan.Pipeline{b.easu, b.rcas} {
		for i, buf := range []*vulkan.Buffer{b.srcB, b.midB, b.outB, b.parB} {
			if err = p.Bind(uint32(i), buf); err != nil {
				b.release()
				return err
			}
		}
	}
	b.ow, b.oh = ow, oh
	return nil
}

func (b *vulkanBackend) src() []byte { return b.srcB.Bytes() }
func (b *vulkanBackend) out() []byte { return b.outB.Bytes() }

func (b *vulkanBackend) run(p *params) error {
	copy(b.parB.Bytes(), paramBytes(p))
	cb, err := b.dev.NewCommandBuffer()
	if err != nil {
		return err
	}
	defer cb.Close()
	gx, gy := uint32((b.ow+group-1)/group), uint32((b.oh+group-1)/group)
	for _, step := range []func() error{
		cb.Begin,
		func() error { return cb.Dispatch(b.easu, gx, gy, 1) },
		cb.Barrier,
		func() error { return cb.Dispatch(b.rcas, gx, gy, 1) },
		cb.End,
	} {
		if err = step(); err != nil {
			return err
		}
	}
	f, err := b.dev.Submit(cb)
	if err != nil {
		return err
	}
	defer f.Close()
	done, err := f.Wait(frameTimeout)
	if err != nil {
		return err
	}
	if !done {
		return fmt.Errorf("gpu: frame not finished after %v", frameTimeout)
	}
	return nil
}

func (b *vulkanBackend) close() {
	b.release()
	for _, p := range []*vulkan.Pipeline{b.easu, b.rcas} {
		if p != nil {
			p.Close()
		}
	}
	if b.sh != nil {
		b.sh.Close()
	}
	if b.dev != nil {
		b.dev.Close()
	}
	b.in.Close()
}
