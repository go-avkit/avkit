package gpu

import (
	"bytes"
	"errors"
	"image"
	"image/color"
	"math"
	"strings"
	"testing"

	"github.com/go-avkit/avkit/upscale"
	"github.com/go-macos/metal"
)

// fake is a backend that runs no kernel: it records what the Scaler asks of
// it, so that the host side is tested on machines without a GPU.
type fake struct {
	setupErr, runErr     error
	setups, runs, closes int
	sb, ob               []byte
	p                    params
	floatOut             bool
}

func (f *fake) name() string { return "fake" }
func (f *fake) setup(sw, sh, ow, oh int, fo bool) error {
	f.setups++
	if f.setupErr != nil {
		return f.setupErr
	}
	f.sb = make([]byte, 4*sw*sh)
	n := 4 * ow * oh
	if fo {
		n *= 4
	}
	f.ob, f.floatOut = make([]byte, n), fo
	return nil
}
func (f *fake) src() []byte { return f.sb }
func (f *fake) out() []byte { return f.ob }
func (f *fake) run(p *params) error {
	f.runs++
	f.p = *p
	if f.runErr != nil {
		return f.runErr
	}
	for i := range f.ob {
		f.ob[i] = byte(i*7 + 1)
	}
	return nil
}
func (f *fake) close() { f.closes++ }

func newFake(t *testing.T, opt *upscale.Options) (*Scaler, *fake) {
	t.Helper()
	f := &fake{}
	if opt == nil {
		opt = upscale.DefaultOptions()
	}
	return newScaler(f, opt), f
}

func TestFakeCopiesRowsIntoTheDestination(t *testing.T) {
	s, f := newFake(t, nil)
	big := image.NewRGBA(image.Rect(0, 0, 40, 30))
	for i := range big.Pix {
		big.Pix[i] = 0xEE
	}
	dst := big.SubImage(image.Rect(3, 2, 3+14, 2+9)).(*image.RGBA)
	if err := s.Upscale(dst, testRGBA("edges", 7, 5, 1)); err != nil {
		t.Fatal(err)
	}
	for y := 0; y < 30; y++ {
		for x := 0; x < 40; x++ {
			o := big.PixOffset(x, y)
			in := x >= 3 && x < 17 && y >= 2 && y < 11
			for c := 0; c < 4; c++ {
				want := byte(0xEE)
				if in {
					want = f.ob[((y-2)*14+(x-3))*4+c]
				}
				if big.Pix[o+c] != want {
					t.Fatalf("pixel (%d,%d) byte %d = %#x, want %#x (inside: %v)", x, y, c, big.Pix[o+c], want, in)
				}
			}
		}
	}
}

func TestFakeParams(t *testing.T) {
	src := testRGBA("noise", 30, 20, 1)
	cases := []struct {
		sharp float32
		rcas  uint32
		k     float32
	}{{0.2, 1, float32(math.Exp2(-0.2))}, {-1, 0, 1}, {0, 1, 1}, {64, 1, float32(math.Exp2(-64))}}
	for _, c := range cases {
		s, f := newFake(t, &upscale.Options{Sharpness: c.sharp})
		if err := s.Upscale(image.NewRGBA(image.Rect(0, 0, 45, 31)), src); err != nil {
			t.Fatal(err)
		}
		sx, ox := axis(30, 45)
		sy, oy := axis(20, 31)
		want := params{SW: 30, SH: 20, OW: 45, OH: 31, SX: sx, OX: ox, SY: sy, OY: oy, K: c.k, RCAS: c.rcas}
		if f.p != want {
			t.Errorf("sharpness %v: params %+v, want %+v", c.sharp, f.p, want)
		}
	}
	// The axis constants are FsrEasuCon's: output sample i at i*scale+off.
	if sc, off := axis(1280, 1920); sc != float32(1280)/1920 || off != 0.5*float32(1280)*(1/float32(1920))-0.5 {
		t.Errorf("axis(1280,1920) = %v, %v", sc, off)
	}
	if sc, off := axis(10, 10); sc != 1 || off != 0 {
		t.Errorf("identity axis = %v, %v, want 1, 0", sc, off)
	}
}

func TestFakeBufferReuseAndGeometry(t *testing.T) {
	s, f := newFake(t, nil)
	a, b := testRGBA("noise", 10, 10, 1), testRGBA("noise", 12, 10, 1)
	steps := []struct {
		src     *image.RGBA
		ow, oh  int
		float   bool
		setups  int
		comment string
	}{
		{a, 20, 20, false, 1, "first frame sets up"},
		{a, 20, 20, false, 1, "same geometry reuses the buffers"},
		{a, 30, 20, false, 2, "another output width"},
		{a, 30, 25, false, 3, "another output height"},
		{b, 30, 25, false, 4, "another source width"},
		{b, 30, 25, true, 5, "float output"},
		{b, 30, 25, true, 5, "float output again"},
	}
	for _, st := range steps {
		if err := s.prepare(st.ow, st.oh, st.src, st.float); err != nil {
			t.Fatal(err)
		}
		if f.setups != st.setups {
			t.Fatalf("%s: %d setups, want %d", st.comment, f.setups, st.setups)
		}
		if f.floatOut != st.float || f.p.Mode != map[bool]uint32{false: 0, true: 1}[st.float] {
			t.Fatalf("%s: float output %v, mode %d", st.comment, f.floatOut, f.p.Mode)
		}
	}
	// A source of the same width and another height is another geometry too.
	if err := s.prepare(30, 25, testRGBA("noise", 12, 11, 1), true); err != nil {
		t.Fatal(err)
	}
	if f.setups != 6 {
		t.Fatalf("another source height: %d setups, want 6", f.setups)
	}
}

func TestFakeFailures(t *testing.T) {
	s, f := newFake(t, nil)
	dst := image.NewRGBA(image.Rect(0, 0, 20, 20))
	src := testRGBA("noise", 10, 10, 1)
	boom := errors.New("boom")
	f.setupErr = boom
	refuses(t, "setup failure", boom, func() error { return s.Upscale(dst, src) })
	if f.runs != 0 {
		t.Fatal("kernels ran after a failed setup")
	}
	f.setupErr = nil
	refuses(t, "frame after a failed setup", nil, func() error { return s.Upscale(dst, src) })
	if f.setups != 2 || f.runs != 1 {
		t.Fatalf("after a failed setup the next frame sets up again: setups %d, runs %d", f.setups, f.runs)
	}
	f.runErr = boom
	if err := s.Upscale(dst, src); !errors.Is(err, boom) {
		t.Fatalf("run failure: %v", err)
	}
}

func TestFakeClose(t *testing.T) {
	s, f := newFake(t, nil)
	s.Close()
	s.Close()
	if f.closes != 1 {
		t.Fatalf("backend closed %d times, want 1", f.closes)
	}
	if err := s.Upscale(image.NewRGBA(image.Rect(0, 0, 20, 20)), testRGBA("noise", 10, 10, 1)); !errors.Is(err, ErrClosed) {
		t.Fatalf("after Close: %v", err)
	}
	if f.setups != 0 || f.runs != 0 {
		t.Fatal("a closed Scaler touched its backend")
	}
}

// refuses runs fn and reports whether it returned err, treating a panic as a
// failure of its own.
func refuses(t *testing.T, what string, want error, fn func() error) {
	t.Helper()
	defer func() {
		if r := recover(); r != nil {
			t.Errorf("%s: raised a runtime error instead of an error value: %v", what, r)
		}
	}()
	if err := fn(); !errors.Is(err, want) {
		t.Errorf("%s: %v, want %v", what, err, want)
	}
}

func TestFakeNilArguments(t *testing.T) {
	s, _ := newFake(t, nil)
	dst := image.NewRGBA(image.Rect(0, 0, 20, 20))
	src := testRGBA("noise", 10, 10, 1)
	refuses(t, "nil source", upscale.ErrNilImage, func() error { return s.Upscale(dst, nil) })
	refuses(t, "nil destination", upscale.ErrNilImage, func() error { return s.Upscale(nil, src) })
}

func TestCheckSizes(t *testing.T) {
	const D = upscale.MaxDimension
	cases := []struct {
		sw, sh, ow, oh int
		want           string // "" for accepted, else a substring of the error
	}{
		{10, 10, 20, 20, ""},
		{10, 10, 40, 40, ""},
		{10, 10, 10, 10, ""},
		{0, 10, 20, 20, "=upscale: invalid size: 0x10 -> 20x20"},
		{10, 0, 20, 20, "=upscale: invalid size: 10x0 -> 20x20"},
		{10, 10, 0, 20, "=upscale: invalid size: 10x10 -> 0x20"},
		{10, 10, 20, 0, "=upscale: invalid size: 10x10 -> 20x0"},
		{-1, 10, 20, 20, "=upscale: invalid size: -1x10 -> 20x20"},
		{D + 1, 1, 100, 100, "dimension above"},
		{1, D + 1, 100, 100, "dimension above"},
		{10000, 10, D + 1, 100, "dimension above"},
		{10, 10000, 100, D + 1, "dimension above"},
		{30000, 30000, 100, 100, "too many pixels"},
		{3000, 3000, 12000, 12000, "too many pixels"},
		{8192, 4096, 16384, 8192, ""},
		{1, 1, 40, 40, "scale above"},
		{10, 10, 20, 40, ""},
		{10, 10, 41, 40, "scale above"},
		{10, 10, 40, 41, "scale above"},
		{10, 10, 9, 20, "would downscale"},
		{10, 10, 20, 9, "would downscale"},
	}
	for _, c := range cases {
		err := checkSizes(c.sw, c.sh, c.ow, c.oh)
		if c.want == "" {
			if err != nil {
				t.Errorf("%dx%d -> %dx%d: %v, want accepted", c.sw, c.sh, c.ow, c.oh, err)
			}
			continue
		}
		if exact, ok := strings.CutPrefix(c.want, "="); ok {
			if err == nil || err.Error() != exact {
				t.Errorf("%dx%d -> %dx%d: %v, want %q", c.sw, c.sh, c.ow, c.oh, err, exact)
			}
			continue
		}
		if !errors.Is(err, upscale.ErrSize) || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%dx%d -> %dx%d: %v, want ErrSize with %q", c.sw, c.sh, c.ow, c.oh, err, c.want)
		}
	}
}

func TestSharpnessLimit(t *testing.T) {
	old := openBackendFn
	defer func() { openBackendFn = old }()
	openBackendFn = func() (backend, error) { return &fake{}, nil }
	for _, c := range []struct {
		v    float32
		fail bool
	}{{64, false}, {65, true}, {-1, false}, {float32(math.NaN()), true}} {
		s, err := OpenOptions(&upscale.Options{Sharpness: c.v})
		if c.fail != errors.Is(err, upscale.ErrSharp) {
			t.Errorf("sharpness %v: %v", c.v, err)
		}
		if s != nil {
			s.Close()
		}
	}
	s, err := Open()
	if err != nil || s.opt.Sharpness != 0.2 {
		t.Fatalf("Open: %v, %+v", err, s)
	}
}

func TestOpenPropagatesBackendError(t *testing.T) {
	old := openBackendFn
	defer func() { openBackendFn = old }()
	boom := errors.New("boom")
	openBackendFn = func() (backend, error) { return nil, boom }
	if s, err := Open(); !errors.Is(err, boom) || s != nil {
		t.Fatalf("Open: %v, %v", s, err)
	}
	openBackendFn = openBackend
	if s, err := Open(); err == nil {
		s.Close()
	} else if !errors.Is(err, ErrUnsupported) {
		t.Fatalf("the real backend's refusal is not ErrUnsupported: %v", err)
	}
}

func TestAlphaRefusal(t *testing.T) {
	s, f := newFake(t, nil)
	dst := image.NewRGBA(image.Rect(0, 0, 20, 20))
	opaqueSrc := testRGBA("noise", 10, 10, 1)
	if err := s.Upscale(dst, opaqueSrc); err != nil {
		t.Fatal(err)
	}
	n := image.NewNRGBA(image.Rect(0, 0, 10, 10))
	for i := 3; i < len(n.Pix); i += 4 {
		n.Pix[i] = 255
	}
	if err := s.Upscale(dst, n); err != nil {
		t.Fatalf("opaque NRGBA: %v", err)
	}
	n.Pix[43] = 254
	runs := f.runs
	refuses(t, "NRGBA with one translucent pixel", ErrAlpha, func() error { return s.Upscale(dst, n) })
	pal := image.NewPaletted(image.Rect(0, 0, 10, 10), color.Palette{color.RGBA{1, 2, 3, 255}, color.RGBA{0, 0, 0, 0}})
	pal.SetColorIndex(1, 1, 1)
	refuses(t, "paletted with a transparent entry in use", ErrAlpha, func() error { return s.Upscale(dst, pal) })
	refuses(t, "image that cannot say it is opaque", ErrAlpha, func() error { return s.Upscale(dst, noOpaque{opaqueSrc}) })
	if f.runs != runs {
		t.Fatal("kernels ran for a refused source")
	}
}

// noOpaque hides the Opaque method of an image.
type noOpaque struct{ m *image.RGBA }

func (n noOpaque) ColorModel() color.Model { return n.m.ColorModel() }
func (n noOpaque) Bounds() image.Rectangle { return n.m.Bounds() }
func (n noOpaque) At(x, y int) color.Color { return n.m.At(x, y) }

func TestPackSources(t *testing.T) {
	rgba := testRGBA("noise", 13, 9, 5)
	sub := rgba.SubImage(image.Rect(2, 3, 11, 8)).(*image.RGBA)
	nrgba := image.NewNRGBA(image.Rect(0, 0, 13, 9))
	gray := image.NewGray(image.Rect(0, 0, 13, 9))
	for i := range nrgba.Pix {
		nrgba.Pix[i] = byte(i * 31)
		if i%4 == 3 {
			nrgba.Pix[i] = 255
		}
	}
	for i := range gray.Pix {
		gray.Pix[i] = byte(i * 17)
	}
	pal := image.NewPaletted(image.Rect(0, 0, 13, 9), color.Palette{color.RGBA{10, 20, 30, 255}, color.RGBA{200, 100, 50, 255}})
	for i := range pal.Pix {
		pal.Pix[i] = uint8(i & 1)
	}
	images := map[string]image.Image{
		"rgba": rgba, "rgba subimage": sub, "nrgba": nrgba, "nrgba subimage": nrgba.SubImage(image.Rect(1, 1, 12, 8)),
		"gray": gray, "gray subimage": gray.SubImage(image.Rect(3, 2, 10, 9)), "paletted": pal, "noOpaque": noOpaque{rgba},
	}
	for _, r := range []image.YCbCrSubsampleRatio{image.YCbCrSubsampleRatio444, image.YCbCrSubsampleRatio422, image.YCbCrSubsampleRatio420,
		image.YCbCrSubsampleRatio440, image.YCbCrSubsampleRatio411, image.YCbCrSubsampleRatio410} {
		m := image.NewYCbCr(image.Rect(0, 0, 13, 9), r)
		for i := range m.Y {
			m.Y[i] = byte(i * 13)
		}
		for i := range m.Cb {
			m.Cb[i], m.Cr[i] = byte(i*29+3), byte(255-i*11)
		}
		images["ycbcr "+r.String()] = m
		images["ycbcr subimage "+r.String()] = m.SubImage(image.Rect(3, 2, 12, 8))
	}
	for name, img := range images {
		b := img.Bounds()
		w, h := b.Dx(), b.Dy()
		got := make([]byte, 4*w*h)
		pack(got, img, w, h)
		want := make([]byte, 0, len(got))
		for y := b.Min.Y; y < b.Max.Y; y++ {
			for x := b.Min.X; x < b.Max.X; x++ {
				c := color.NRGBAModel.Convert(img.At(x, y)).(color.NRGBA)
				want = append(want, c.R, c.G, c.B, 255)
			}
		}
		if !bytes.Equal(got, want) {
			t.Errorf("%s: packed bytes differ from the colour model's", name)
		}
	}
}

func TestYCCMatchesTheStandardLibrary(t *testing.T) {
	for y := 0; y < 256; y += 5 {
		for cb := 0; cb < 256; cb += 3 {
			for cr := 0; cr < 256; cr += 3 {
				r, g, b := ycc(uint8(y), uint8(cb), uint8(cr))
				wr, wg, wb := color.YCbCrToRGB(uint8(y), uint8(cb), uint8(cr))
				if r != wr || g != wg || b != wb {
					t.Fatalf("ycc(%d,%d,%d) = %d,%d,%d, want %d,%d,%d", y, cb, cr, r, g, b, wr, wg, wb)
				}
			}
		}
	}
}

func TestParamsLayout(t *testing.T) {
	if n := len(paramBytes(&params{})); n != 48 {
		t.Fatalf("params is %d bytes, the kernels expect 48", n)
	}
	p := params{SW: 1, SH: 2, OW: 3, OH: 4, SX: 1, K: 1, RCAS: 7, Mode: 9}
	b := paramBytes(&p)
	if b[0] != 1 || b[4] != 2 || b[8] != 3 || b[12] != 4 || b[28] != 0 || b[32+3] != 0x3f || b[36] != 7 || b[40] != 9 {
		t.Fatalf("params bytes %v", b)
	}
	f := []float32{1, 2.5}
	if g := floatsOf(unsafeBytes(f)); len(g) != 2 || g[1] != 2.5 {
		t.Fatalf("floatsOf: %v", g)
	}
}

func unsafeBytes(f []float32) []byte {
	b := make([]byte, 0, 4*len(f))
	for _, v := range f {
		u := math.Float32bits(v)
		b = append(b, byte(u), byte(u>>8), byte(u>>16), byte(u>>24))
	}
	return b
}

func TestMetalOpenErrors(t *testing.T) {
	old := metalDefault
	defer func() { metalDefault = old }()
	for _, c := range []struct {
		err         error
		unsupported bool
	}{{metal.ErrUnsupported, true}, {metal.ErrNoDevice, true}, {errors.New("other"), false}} {
		metalDefault = func() (*metal.Device, error) { return nil, c.err }
		b, err := openMetal()
		if b != nil || err == nil || errors.Is(err, ErrUnsupported) != c.unsupported {
			t.Errorf("Default fails with %v: backend %v, error %v", c.err, b, err)
		}
	}
}
