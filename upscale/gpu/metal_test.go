package gpu

import (
	"errors"
	"strings"
	"testing"
)

// metalOrSkip opens the Metal backend with the given source and kernel names,
// or skips visibly when this machine has no Metal.
func metalOrSkip(t *testing.T, src, easu, rcas string) (backend, error) {
	t.Helper()
	b, err := openMetalWith(src, easu, rcas)
	if errors.Is(err, ErrUnsupported) {
		t.Skipf("SKIPPED: no Metal here (%v)", err)
	}
	return b, err
}

func TestMetalRefusesBadSource(t *testing.T) {
	b, err := metalOrSkip(t, "this is not Metal", "easu", "rcas")
	if err == nil || b != nil {
		t.Fatalf("a source that does not compile: %v, %v", b, err)
	}
	t.Logf("compiler said: %v", err)
	if !strings.Contains(err.Error(), "error") {
		t.Errorf("the compiler's own message is expected: %v", err)
	}
}

func TestMetalRefusesMissingKernels(t *testing.T) {
	for _, c := range []struct{ easu, rcas string }{{"nope", "rcas"}, {"easu", "nope"}} {
		b, err := metalOrSkip(t, mslSource, c.easu, c.rcas)
		if err == nil || b != nil {
			t.Errorf("kernels %q, %q: %v, %v", c.easu, c.rcas, b, err)
		}
	}
}

func TestMetalRefusesAnImpossibleGeometry(t *testing.T) {
	b, err := metalOrSkip(t, mslSource, "easu", "rcas")
	if err != nil {
		t.Fatal(err)
	}
	defer b.close()
	// 4*sw*sh bytes, then 16*ow*oh twice: each of the three requests is too
	// large for a buffer in turn.
	for _, g := range [][4]int{{1 << 30, 1 << 30, 1, 1}, {1, 1, 1 << 30, 1 << 30}} {
		if err := b.setup(g[0], g[1], g[2], g[3], true); err == nil {
			t.Errorf("setup%v accepted", g)
		}
	}
	// The backend still works afterwards.
	if err := b.setup(4, 4, 8, 8, false); err != nil {
		t.Fatal(err)
	}
}
