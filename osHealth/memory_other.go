//go:build !freebsd

package osHealth

import "github.com/shirou/gopsutil/v4/mem"

func adjustVirtualMemory(*mem.VirtualMemoryStat) {}
