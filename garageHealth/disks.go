//go:build linux

package garageHealth

import (
	"fmt"
	"os"
	"path/filepath"
	"syscall"
)

type statfsResult struct {
	TotalBytes uint64
	AvailBytes uint64
	UsedBytes  uint64
}

type diskProber func(path string) (statfsResult, error)

func defaultDiskProbe(path string) (statfsResult, error) {
	fi, err := os.Stat(path)
	if err != nil {
		return statfsResult{}, err
	}
	if !fi.IsDir() {
		return statfsResult{}, fmt.Errorf("%s is not a directory", path)
	}
	var st syscall.Statfs_t
	if err := syscall.Statfs(path, &st); err != nil {
		return statfsResult{}, err
	}
	bsize := uint64(st.Bsize)
	total := st.Blocks * bsize
	avail := st.Bavail * bsize
	free := st.Bfree * bsize
	var used uint64
	if total >= free {
		used = total - free
	}
	return statfsResult{
		TotalBytes: total,
		AvailBytes: avail,
		UsedBytes:  used,
	}, nil
}

func CheckDisks(metadataDir string, dataDirs []string, cfg GarageConfig) []DiskStatus {
	return checkDisksWithProber(metadataDir, dataDirs, cfg, defaultDiskProbe)
}

func checkDisksWithProber(metadataDir string, dataDirs []string, cfg GarageConfig, probe diskProber) []DiskStatus {
	type target struct {
		role string
		path string
		warn float64
		crit float64
	}
	var targets []target
	seen := make(map[string]bool)

	add := func(role, p string, warn, crit float64) {
		clean := filepath.Clean(p)
		if p == "" || seen[role+":"+clean] {
			return
		}
		seen[role+":"+clean] = true
		targets = append(targets, target{role: role, path: clean, warn: warn, crit: crit})
	}

	if metadataDir != "" {
		add("metadata", metadataDir, cfg.Garage.Thresholds.MetadataDiskWarnPct, cfg.Garage.Thresholds.MetadataDiskCritPct)
	}
	for _, d := range dataDirs {
		add("data", d, cfg.Garage.Thresholds.DataDiskWarnPct, cfg.Garage.Thresholds.DataDiskCritPct)
	}

	results := make([]DiskStatus, 0, len(targets))
	for _, t := range targets {
		ds := DiskStatus{
			Role: t.role,
			Path: t.path,
		}
		res, err := probe(t.path)
		if err != nil {
			ds.Accessible = false
			ds.Status = "critical"
			ds.Error = err.Error()
			results = append(results, ds)
			continue
		}

		ds.Accessible = true
		ds.TotalBytes = res.TotalBytes
		ds.AvailBytes = res.AvailBytes
		ds.UsedBytes = res.UsedBytes
		denom := res.UsedBytes + res.AvailBytes
		if denom > 0 {
			ds.UsedPct = float64(res.UsedBytes) * 100 / float64(denom)
		}

		switch {
		case ds.UsedPct >= t.crit:
			ds.Status = "critical"
		case ds.UsedPct >= t.warn:
			ds.Status = "warning"
		default:
			ds.Status = "ok"
		}
		results = append(results, ds)
	}
	return results
}
