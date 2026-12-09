//go:build linux

package garageHealth

import (
	"os"
	"path/filepath"
	"testing"
)

func TestCountRPCEstablishedFromProcNetFiles(t *testing.T) {
	dir := t.TempDir()
	// Port 3901 = 0x0F3D. State 01 = ESTABLISHED, 0A = LISTEN, 06 = TIME_WAIT.
	tcp4 := `  sl  local_address rem_address   st tx_queue rx_queue tr tm->when retrnsmt   uid  timeout inode
   0: 00000000:0F3D 00000000:0000 0A 00000000:00000000 00:00000000 00000000     0        0 1001
   1: 0A000001:0F3D 0A000002:C350 01 00000000:00000000 00:00000000 00000000     0        0 1002
   2: 0A000001:D431 0A000003:0F3D 01 00000000:00000000 00:00000000 00000000     0        0 1003
   3: 0A000001:0F3D 0A000004:C351 06 00000000:00000000 00:00000000 00000000     0        0 1004
   4: 0A000001:0F3C 0A000005:C352 01 00000000:00000000 00:00000000 00000000     0        0 1005
`
	tcp6 := `  sl  local_address                         remote_address                        st tx_queue rx_queue tr tm->when retrnsmt   uid  timeout inode
   0: 00000000000000000000000000000000:0F3D 00000000000000000000000000000000:0000 0A 00000000:00000000 00:00000000 00000000     0        0 2001
   1: 0000000000000000FFFF00000A000001:0F3D 0000000000000000FFFF00000A000006:E100 01 00000000:00000000 00:00000000 00000000     0        0 2002
`
	f4 := filepath.Join(dir, "tcp")
	f6 := filepath.Join(dir, "tcp6")
	if err := os.WriteFile(f4, []byte(tcp4), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(f6, []byte(tcp6), 0600); err != nil {
		t.Fatal(err)
	}

	st := countRPCEstablishedFromFiles(3901, 3, f4, f6)
	if st.Error != "" {
		t.Fatalf("unexpected error: %s", st.Error)
	}
	if st.Established != 3 {
		t.Errorf("Established = %d, want 3", st.Established)
	}
	if !st.Exceeded {
		t.Errorf("Exceeded = false, want true for 3 >= 3")
	}

	stOK := countRPCEstablishedFromFiles(3901, 10, f4, f6)
	if stOK.Exceeded {
		t.Errorf("Exceeded = true, want false for 3 < 10")
	}
}
