package osHealth

import (
	"math"
	"testing"

	"github.com/shirou/gopsutil/v4/mem"
)

func TestAdjustMemoryForZFSARC(t *testing.T) {
	const monostorTotal uint64 = 68619943936
	const monostorWantUsed uint64 = 14647422200

	cases := []struct {
		name        string
		stat        mem.VirtualMemoryStat
		arcSize     uint64
		arcMin      uint64
		wantAvail   uint64
		wantUsed    uint64
		wantUsedPct float64
	}{
		{
			name: "monostor real sample",
			stat: mem.VirtualMemoryStat{
				Total:       monostorTotal,
				Available:   5511737344,
				Used:        63108206592,
				UsedPercent: 91.9677326269,
				Wired:       54584705024,
			},
			arcSize:     50605157640,
			arcMin:      2144373248,
			wantAvail:   53972521736,
			wantUsed:    monostorWantUsed,
			wantUsedPct: float64(monostorWantUsed) / float64(monostorTotal) * 100.0,
		},
		{
			name: "arcSize equals arcMin",
			stat: mem.VirtualMemoryStat{
				Total:       1000,
				Available:   200,
				Used:        800,
				UsedPercent: 80,
				Wired:       500,
			},
			arcSize:     300,
			arcMin:      300,
			wantAvail:   200,
			wantUsed:    800,
			wantUsedPct: 80,
		},
		{
			name: "arcSize below arcMin",
			stat: mem.VirtualMemoryStat{
				Total:       1000,
				Available:   200,
				Used:        800,
				UsedPercent: 80,
				Wired:       500,
			},
			arcSize:     100,
			arcMin:      300,
			wantAvail:   200,
			wantUsed:    800,
			wantUsedPct: 80,
		},
		{
			name: "arcSize zero",
			stat: mem.VirtualMemoryStat{
				Total:       1000,
				Available:   200,
				Used:        800,
				UsedPercent: 80,
				Wired:       500,
			},
			arcSize:     0,
			arcMin:      0,
			wantAvail:   200,
			wantUsed:    800,
			wantUsedPct: 80,
		},
		{
			name: "reclaimable capped by Wired",
			stat: mem.VirtualMemoryStat{
				Total:       1000,
				Available:   100,
				Used:        900,
				UsedPercent: 90,
				Wired:       200,
			},
			arcSize:     600,
			arcMin:      100,
			wantAvail:   300,
			wantUsed:    700,
			wantUsedPct: 70,
		},
		{
			name: "reclaimable capped by Total",
			stat: mem.VirtualMemoryStat{
				Total:       1000,
				Available:   800,
				Used:        200,
				UsedPercent: 20,
				Wired:       500,
			},
			arcSize:     500,
			arcMin:      100,
			wantAvail:   1000,
			wantUsed:    0,
			wantUsedPct: 0,
		},
		{
			name: "Wired zero falls back to Total cap",
			stat: mem.VirtualMemoryStat{
				Total:       1000,
				Available:   200,
				Used:        800,
				UsedPercent: 80,
				Wired:       0,
			},
			arcSize:     600,
			arcMin:      100,
			wantAvail:   700,
			wantUsed:    300,
			wantUsedPct: 30,
		},
		{
			name: "Available already exceeds Total",
			stat: mem.VirtualMemoryStat{
				Total:       1000,
				Available:   1200,
				Used:        0,
				UsedPercent: 0,
				Wired:       100,
			},
			arcSize:     500,
			arcMin:      100,
			wantAvail:   1000,
			wantUsed:    0,
			wantUsedPct: 0,
		},
		{
			name: "Total zero",
			stat: mem.VirtualMemoryStat{
				Total:       0,
				Available:   0,
				Used:        0,
				UsedPercent: 0,
				Wired:       100,
			},
			arcSize:     500,
			arcMin:      100,
			wantAvail:   0,
			wantUsed:    0,
			wantUsedPct: 0,
		},
	}

	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got := c.stat
			adjustMemoryForZFSARC(&got, c.arcSize, c.arcMin)

			if got.Available != c.wantAvail {
				t.Errorf("Available = %d, want %d", got.Available, c.wantAvail)
			}
			if got.Used != c.wantUsed {
				t.Errorf("Used = %d, want %d", got.Used, c.wantUsed)
			}
			if math.IsNaN(got.UsedPercent) || math.Abs(got.UsedPercent-c.wantUsedPct) > 1e-6 {
				t.Errorf("UsedPercent = %v, want %v", got.UsedPercent, c.wantUsedPct)
			}
		})
	}
}

func TestAdjustMemoryForZFSARCNil(t *testing.T) {
	adjustMemoryForZFSARC(nil, 500, 100)
}
