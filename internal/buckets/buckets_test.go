package buckets

import "testing"

func TestGCSSoftDeleteAllowed(t *testing.T) {
	for days, want := range map[int]bool{0: true, 1: false, 6: false, 7: true, 30: true, 90: true, 91: false, 365: false, -1: false} {
		if got := GCSSoftDeleteAllowed(days); got != want {
			t.Errorf("GCSSoftDeleteAllowed(%d) = %t", days, got)
		}
	}
	// The default is one Cloud Storage takes, so a bucket made without a
	// choice is accepted on every cloud.
	if !GCSSoftDeleteAllowed(DefaultRecoveryDays) {
		t.Error("the default recovery window is not a soft delete Cloud Storage takes")
	}
}
