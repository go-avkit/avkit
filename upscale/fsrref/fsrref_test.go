package fsrref

import (
	"math"
	"testing"
)

// A flat picture stays flat through EASU and RCAS: every tap has the same
// colour, so the normalised sum is that colour whatever the weights.
func TestFlatStaysFlat(t *testing.T) {
	m := New(7, 5)
	for i := range m.Pix {
		m.Pix[i] = [3]float64{0.25, 0.5, 0.75}
	}
	for _, stops := range []float64{-1, 0, 2} {
		out := Upscale(m, 13, 9, stops)
		if out.W != 13 || out.H != 9 {
			t.Fatalf("size %dx%d", out.W, out.H)
		}
		for i, px := range out.Pix {
			for q, v := range px {
				// RCAS normalises with FSR's approximate reciprocal, which is
				// 0.32 % low at the 1/4 a flat picture gives it.
				if math.Abs(v-m.Pix[0][q]) > 4e-3*m.Pix[0][q] {
					t.Fatalf("stops=%v px %d ch %d: %v", stops, i, q, v)
				}
			}
		}
	}
}

// At clamps its coordinates to the picture.
func TestAtClamps(t *testing.T) {
	m := New(2, 2)
	m.Pix = [][3]float64{{1}, {2}, {3}, {4}}
	for _, c := range []struct {
		x, y int
		want float64
	}{{-5, -5, 1}, {9, -1, 2}, {-1, 9, 3}, {9, 9, 4}, {1, 0, 2}} {
		if got := m.At(c.x, c.y)[0]; got != c.want {
			t.Errorf("At(%d,%d) = %v, want %v", c.x, c.y, got, c.want)
		}
	}
}

// On a black ring RCAS divides by zero in the reference; the GPU max keeps
// the result finite, and a NaN operand on either side yields the other.
func TestBlackRingFinite(t *testing.T) {
	m := New(3, 3)
	m.Pix[4] = [3]float64{0.8, 0.1, 0.3}
	for _, v := range RCASPixel(m, 1, 1, 1) {
		if math.IsNaN(v) || math.IsInf(v, 0) {
			t.Fatalf("not finite: %v", v)
		}
	}
	nan := math.NaN()
	if gpuMax(nan, 2) != 2 || gpuMax(3, nan) != 3 || gpuMax(1, 4) != 4 {
		t.Fatal("gpuMax")
	}
}
