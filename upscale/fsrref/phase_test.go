package fsrref

import (
	"math/big"
	"testing"
)

// TestPhase checks the integer position against exact rationals: f + num/den
// is (i+0.5)*in/out - 0.5, with 0 <= num < den, for every sample of ratios
// that include the ones whose positions are integers (both sizes odd).
func TestPhase(t *testing.T) {
	for _, c := range [][2]int{{1, 1}, {1, 4}, {16, 48}, {640, 1920}, {21, 35}, {720, 1080}, {7, 9}, {32768, 32768}} {
		in, out := c[0], c[1]
		ties := 0
		for i := 0; i < out; i++ {
			f, num, den := Phase(in, out, i)
			if num < 0 || num >= den {
				t.Fatalf("%d->%d i=%d: fraction %d/%d outside [0,1)", in, out, i, num, den)
			}
			want := new(big.Rat).SetFrac64((2*int64(i)+1)*int64(in)-int64(out), 2*int64(out))
			got := new(big.Rat).Add(new(big.Rat).SetInt64(int64(f)), new(big.Rat).SetFrac64(num, den))
			if got.Cmp(want) != 0 {
				t.Fatalf("%d->%d i=%d: got %v, want %v", in, out, i, got, want)
			}
			if num == 0 {
				ties++
			}
		}
		if f, _, _ := Phase(in, out, 0); in < out && f != -1 {
			t.Errorf("%d->%d: first sample has floor %d, want -1", in, out, f)
		}
		t.Logf("%d->%d: %d of %d positions are integers", in, out, ties, out)
	}
	if _, num, _ := Phase(16, 48, 1); num != 0 {
		t.Errorf("16->48 sample 1 is at 0 exactly, got fraction numerator %d", num)
	}
}
