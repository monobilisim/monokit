package osHealth

import "github.com/shirou/gopsutil/v4/mem"

// FreeBSD counts ZFS ARC inside Wired memory, so gopsutil excludes reclaimable ARC from Available.
func adjustMemoryForZFSARC(v *mem.VirtualMemoryStat, arcSize, arcMin uint64) {
	if v == nil || v.Total == 0 {
		return
	}
	if v.Available >= v.Total {
		v.Available = v.Total
		v.Used = 0
		v.UsedPercent = 0
		return
	}
	if arcSize <= arcMin {
		return
	}

	reclaimable := min(arcSize-arcMin, v.Total-v.Available)
	if v.Wired > 0 {
		reclaimable = min(reclaimable, v.Wired)
	}

	v.Available += reclaimable
	v.Used = v.Total - v.Available
	v.UsedPercent = float64(v.Used) / float64(v.Total) * 100.0
}
