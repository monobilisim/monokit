//go:build freebsd

package osHealth

import (
	"github.com/shirou/gopsutil/v4/mem"
	"golang.org/x/sys/unix"
)

func adjustVirtualMemory(v *mem.VirtualMemoryStat) {
	arcSize, err := unix.SysctlUint64("kstat.zfs.misc.arcstats.size")
	if err != nil {
		return
	}
	arcMin, err := unix.SysctlUint64("kstat.zfs.misc.arcstats.c_min")
	if err != nil {
		return
	}
	adjustMemoryForZFSARC(v, arcSize, arcMin)
}
