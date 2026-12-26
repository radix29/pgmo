package pgmo

import "testing"

// procost and prorows are real: widened, 0.1 must stay 0.1 in Properties.
func TestWidenReal(t *testing.T) {
	for _, want := range []float64{0, 0.1, 0.0025, 1, 100, 1000, 1234.5, 1e6, 3.4e38} {
		if got := widenReal(float64(float32(want))); got != want {
			t.Errorf("widenReal(%v) = %v", want, got)
		}
	}
}
