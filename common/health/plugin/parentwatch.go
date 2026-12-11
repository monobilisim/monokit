package plugin

import (
	"os"
	"time"
)

// ExitWhenParentDies terminates the plugin process once the monokit host that
// spawned it is gone. go-plugin does not do this on its own: if the host exits
// without calling Kill (crash, timeout, SIGKILL), a plugin blocked in Collect
// (e.g. on an unreachable Kubernetes API) is reparented and lives forever.
// Call it from a plugin's main before plugin.Serve.
func ExitWhenParentDies(interval time.Duration) {
	parent := os.Getppid()
	go func() {
		ticker := time.NewTicker(interval)
		defer ticker.Stop()
		for range ticker.C {
			if os.Getppid() != parent {
				os.Exit(1)
			}
		}
	}()
}
