//go:build windows

package winHealth

import (
	"encoding/json"
	"os"
	"testing"
)

// TestCollectRDSLive prints what collectRDS reads on this host. It changes
// nothing and sends no alarm; set MONOKIT_LIVE_RDS=1 to run it.
func TestCollectRDSLive(t *testing.T) {
	if os.Getenv("MONOKIT_LIVE_RDS") == "" {
		t.Skip("set MONOKIT_LIVE_RDS=1 to read the RDS licensing state of this host")
	}
	info := collectRDS()
	if info == nil {
		t.Log("not a Remote Desktop Session Host or RD license server")
		return
	}
	// Fill in the problems without alarming.
	h := &rdsHarness{alarms: newFakeAlarms(), issues: &fakeIssues{}, st: memStore{}}
	h.run(info)

	data, _ := json.MarshalIndent(info, "", "  ")
	t.Logf("%s\n%s", data, info.render())
	for _, c := range h.alarms.calls {
		if c.Kind == "down" {
			t.Logf("would alarm %s: %s", c.Key, c.Message)
		}
	}
}
