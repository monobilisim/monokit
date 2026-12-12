//go:build freebsd

package osHealth

import (
	"testing"

	"github.com/shirou/gopsutil/v4/mem"
	"golang.org/x/sys/unix"
)

func TestGetVirtualMemoryFreeBSDZFSARC(t *testing.T) {
	adj, err := GetVirtualMemory()
	if err != nil {
		t.Fatalf("GetVirtualMemory() error: %v", err)
	}
	if adj.Total == 0 {
		t.Fatal("adjusted Total is 0")
	}
	if adj.Used > adj.Total {
		t.Fatalf("adjusted Used (%d) > Total (%d)", adj.Used, adj.Total)
	}
	if adj.UsedPercent < 0 || adj.UsedPercent > 100 {
		t.Fatalf("adjusted UsedPercent out of range: %v", adj.UsedPercent)
	}

	arcSize, err := unix.SysctlUint64("kstat.zfs.misc.arcstats.size")
	if err != nil {
		return
	}
	arcMin, err := unix.SysctlUint64("kstat.zfs.misc.arcstats.c_min")
	if err != nil {
		return
	}

	raw, err := mem.VirtualMemory()
	if err != nil {
		t.Fatalf("mem.VirtualMemory() error: %v", err)
	}
	adjusted := *raw
	adjustMemoryForZFSARC(&adjusted, arcSize, arcMin)

	t.Logf("raw: total=%d avail=%d used=%d (%.2f%%) wired=%d",
		raw.Total, raw.Available, raw.Used, raw.UsedPercent, raw.Wired)
	t.Logf("arc: size=%d c_min=%d", arcSize, arcMin)
	t.Logf("adj: total=%d avail=%d used=%d (%.2f%%)",
		adjusted.Total, adjusted.Available, adjusted.Used, adjusted.UsedPercent)

	if arcSize > arcMin && raw.Available < raw.Total && adjusted.UsedPercent >= raw.UsedPercent {
		t.Fatalf("expected adjusted UsedPercent (%.2f%%) < raw UsedPercent (%.2f%%)",
			adjusted.UsedPercent, raw.UsedPercent)
	}
}
