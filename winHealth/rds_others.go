//go:build !windows

package winHealth

// collectRDS is Windows-only.
func collectRDS() *RDSInfo { return nil }
