package gpu

import (
	"errors"
	"fmt"

	"github.com/go-macos/metal"
)

type metalBackend struct {
	dev        *metal.Device
	lib        *metal.Library
	easu, rcas *metal.Pipeline
	srcB, eB   *metal.Buffer
	outB, phB  *metal.Buffer
	ow, oh     int
}

// metalDefault is replaced by the tests.
var metalDefault = metal.Default

func openMetal() (backend, error) { return openMetalWith(mslSource, "easu", "rcas") }

// openMetalWith compiles src and takes the two kernels by name.
func openMetalWith(src, easu, rcas string) (backend, error) {
	dev, err := metalDefault()
	if err != nil {
		if errors.Is(err, metal.ErrUnsupported) || errors.Is(err, metal.ErrNoDevice) {
			return nil, fmt.Errorf("%w: %v", ErrUnsupported, err)
		}
		return nil, err
	}
	b := &metalBackend{dev: dev}
	if err = b.compile(src, easu, rcas); err != nil {
		b.close()
		return nil, err
	}
	return b, nil
}

func (b *metalBackend) compile(src, easu, rcas string) (err error) {
	if b.lib, err = b.dev.Compile(src); err != nil {
		return err
	}
	if b.easu, err = b.lib.Pipeline(easu); err != nil {
		return err
	}
	b.rcas, err = b.lib.Pipeline(rcas)
	return err
}

func (b *metalBackend) name() string { return "metal: " + b.dev.Name() }

func (b *metalBackend) release() {
	for _, buf := range []*metal.Buffer{b.srcB, b.eB, b.outB, b.phB} {
		if buf != nil {
			buf.Close()
		}
	}
	b.srcB, b.eB, b.outB, b.phB = nil, nil, nil, nil
}

func (b *metalBackend) setup(sw, sh, ow, oh int, floatOut bool) error {
	b.release()
	outPx := 4
	if floatOut {
		outPx = 16
	}
	for _, a := range []struct {
		buf  **metal.Buffer
		size int
	}{{&b.srcB, 4 * sw * sh}, {&b.eB, 16 * ow * oh}, {&b.outB, outPx * ow * oh}, {&b.phB, 8 * (ow + oh)}} {
		var err error
		if *a.buf, err = b.dev.NewBuffer(a.size); err != nil {
			b.release()
			return err
		}
	}
	copy(b.phB.Bytes(), floatBytes(phaseTable(sw, sh, ow, oh)))
	b.ow, b.oh = ow, oh
	return nil
}

func (b *metalBackend) src() []byte { return b.srcB.Bytes() }
func (b *metalBackend) out() []byte { return b.outB.Bytes() }

func (b *metalBackend) run(p *params) error {
	return b.dev.Run(func(e *metal.Encoder) {
		e.Use(b.easu)
		e.Buffer(0, b.srcB)
		e.Buffer(1, b.eB)
		metal.Constant(e, 2, p)
		e.Buffer(3, b.phB)
		e.Dispatch(b.ow, b.oh)
		e.Use(b.rcas)
		e.Buffer(0, b.eB)
		e.Buffer(1, b.outB)
		metal.Constant(e, 2, p)
		e.Dispatch(b.ow, b.oh)
	})
}

func (b *metalBackend) close() {
	b.release()
	if b.easu != nil {
		b.easu.Close()
	}
	if b.rcas != nil {
		b.rcas.Close()
	}
	if b.lib != nil {
		b.lib.Close()
	}
	b.dev.Close()
}
