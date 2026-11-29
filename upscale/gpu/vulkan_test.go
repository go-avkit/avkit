package gpu

import "testing"

// TestShaderCompiles needs no device: the WGSL must parse, check and emit to
// SPIR-V (with and without the RTE mode) on every platform.
func TestShaderCompiles(t *testing.T) {
	for _, rte := range []bool{false, true} {
		w, err := spirvOf(wgslSource, "easu", "rcas", rte)
		if err != nil {
			t.Fatalf("rte %v: %v", rte, err)
		}
		if len(w) < 100 || w[0] != 0x07230203 {
			t.Fatalf("rte %v: %d words, magic %#x", rte, len(w), w[0])
		}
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
