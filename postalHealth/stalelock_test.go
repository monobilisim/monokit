//go:build linux

package postalHealth

import "testing"

// Only statuses after which Postal never delivers again may have their queued row deleted; deleting a
// SoftFail/Pending/Held row would drop a message that still has to be sent.
func TestFinishedMessageStatus(t *testing.T) {
	cases := map[string]bool{
		"Sent":      true,
		"HardFail":  true,
		"Bounced":   true,
		"Pending":   false,
		"SoftFail":  false,
		"Held":      false,
		"Processed": false,
		"":          false,
	}
	for status, want := range cases {
		if got := finishedMessageStatus(status); got != want {
			t.Errorf("finishedMessageStatus(%q) = %v, want %v", status, got, want)
		}
	}
}
