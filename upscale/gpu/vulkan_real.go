package gpu

import (
	"fmt"

	"github.com/go-gfx/vulkan"
)

// realDev is a go-gfx/vulkan device behind vkDev. The objects it hands out
// are the binding's own and come back to it, so the assertions below cannot
// fail for objects it made.
type realDev struct {
	in *vulkan.Instance
	d  *vulkan.Device
}

// realOpen opens the instance, the best physical device and a logical device.
func realOpen() (vkDev, error) {
	var in *vulkan.Instance
	var pd *vulkan.PhysicalDevice
	var d *vulkan.Device
	err := first(
		func() (e error) { in, e = vulkan.Open(vulkan.Options{ApplicationName: "avkit"}); return },
		func() (e error) { pd, e = in.Pick(vulkan.Filter{}); return },
		func() (e error) { d, e = pd.Open(); return },
	)
	var out vkDev
	if err == nil {
		out = &realDev{in: in, d: d}
	} else if in != nil {
		in.Close()
	}
	return out, err
}

func (r *realDev) NewBuffer(n uint64, u vulkan.BufferUsage) (vkBuf, error) {
	return r.d.NewBuffer(n, u)
}
func (r *realDev) NewDeviceBuffer(n uint64, u vulkan.BufferUsage) (vkBuf, error) {
	return r.d.NewDeviceBuffer(n, u)
}
func (r *realDev) NewReadbackBuffer(n uint64, u vulkan.BufferUsage) (vkBuf, error) {
	return r.d.NewReadbackBuffer(n, u)
}
func (r *realDev) NewShader(w []uint32) (closer, error) { return r.d.NewShader(w) }
func (r *realDev) NewComputePipeline(sh closer, entry string, binds []vulkan.Binding) (closer, error) {
	return r.d.NewComputePipeline(sh.(*vulkan.Shader), entry, binds)
}
func (r *realDev) Bind(p closer, binding uint32, b vkBuf) error {
	return p.(*vulkan.Pipeline).Bind(binding, b.(*vulkan.Buffer))
}
func (r *realDev) NewCommandBuffer() (closer, error) { return r.d.NewCommandBuffer() }
func (r *realDev) Begin(c closer) error              { return c.(*vulkan.CommandBuffer).Begin() }
func (r *realDev) Dispatch(c, p closer, x, y, z uint32) error {
	return c.(*vulkan.CommandBuffer).Dispatch(p.(*vulkan.Pipeline), x, y, z)
}
func (r *realDev) Barrier(c closer) error { return c.(*vulkan.CommandBuffer).Barrier() }
func (r *realDev) End(c closer) error     { return c.(*vulkan.CommandBuffer).End() }
func (r *realDev) Submit(c closer) (vkFence, error) {
	return r.d.Submit(c.(*vulkan.CommandBuffer))
}
func (r *realDev) RTE() bool { return r.d.Info().RoundingModeRTEFloat32 }
func (r *realDev) Name() string {
	i := r.d.Info()
	return fmt.Sprintf("vulkan: %s (%s)", i.Name, i.DriverName)
}
func (r *realDev) Close() {
	r.d.Close()
	r.in.Close()
}
