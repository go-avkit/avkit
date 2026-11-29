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
	outB       *metal.Buffer
	ow, oh     int
}

func openMetal() (backend, error) {
	dev, err := metal.Default()
	if err != nil {
		if errors.Is(err, metal.ErrUnsupported) || errors.Is(err, metal.ErrNoDevice) {
			return nil, fmt.Errorf("%w: %v", ErrUnsupported, err)
		}
		return nil, err
	}
	b := &metalBackend{dev: dev}
	if b.lib, err = dev.Compile(mslSource); err != nil {
		b.close()
		return nil, err
	}
	if b.easu, err = b.lib.Pipeline("easu"); err != nil {
		b.close()
		return nil, err
	}
	if b.rcas, err = b.lib.Pipeline("rcas"); err != nil {
		b.close()
		return nil, err
	}
	return b, nil
}

func (b *metalBackend) name() string { return "metal: " + b.dev.Name() }

func (b *metalBackend) release() {
	for _, buf := range []*metal.Buffer{b.srcB, b.eB, b.outB} {
		if buf != nil {
			buf.Close()
		}
	}
	b.srcB, b.eB, b.outB = nil, nil, nil
}

func (b *metalBackend) setup(sw, sh, ow, oh int, floatOut bool) (err error) {
	b.release()
	defer func() {
		if err != nil {
			b.release()
		}
	}()
	outPx := 4
	if floatOut {
		outPx = 16
	}
	if b.srcB, err = b.dev.NewBuffer(4 * sw * sh); err != nil {
		return err
	}
	if b.eB, err = b.dev.NewBuffer(16 * ow * oh); err != nil {
		return err
	}
	if b.outB, err = b.dev.NewBuffer(outPx * ow * oh); err != nil {
		return err
	}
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
