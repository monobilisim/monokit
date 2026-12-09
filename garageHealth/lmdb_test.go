//go:build linux

package garageHealth

import (
	"encoding/binary"
	"math"
	"os"
	"path/filepath"
	"testing"
)

func buildLMDBMetaPage(magic, version uint32, mapSize uint64, psize uint32, branch, leaf, overflow, entries, lastPg, txnID uint64) []byte {
	page := make([]byte, 4096)
	binary.LittleEndian.PutUint32(page[16:20], magic)
	binary.LittleEndian.PutUint32(page[20:24], version)
	binary.LittleEndian.PutUint64(page[32:40], mapSize)
	binary.LittleEndian.PutUint32(page[40:44], psize)
	binary.LittleEndian.PutUint64(page[48:56], branch)
	binary.LittleEndian.PutUint64(page[56:64], leaf)
	binary.LittleEndian.PutUint64(page[64:72], overflow)
	binary.LittleEndian.PutUint64(page[72:80], entries)
	binary.LittleEndian.PutUint64(page[136:144], lastPg)
	binary.LittleEndian.PutUint64(page[144:152], txnID)
	return page
}

func writeTestMDB(t *testing.T, page0, page1 []byte) string {
	t.Helper()
	metaDir := t.TempDir()
	lmdbDir := filepath.Join(metaDir, "db.lmdb")
	if err := os.MkdirAll(lmdbDir, 0755); err != nil {
		t.Fatal(err)
	}
	buf := append(append([]byte(nil), page0...), page1...)
	if err := os.WriteFile(filepath.Join(lmdbDir, "data.mdb"), buf, 0600); err != nil {
		t.Fatal(err)
	}
	return metaDir
}

func TestReadLMDBStatsSelectsHigherTxnID(t *testing.T) {
	const oneGiB = uint64(1024 * 1024 * 1024)
	p0 := buildLMDBMetaPage(lmdbMagic, 1, oneGiB, 4096, 10, 100, 5, 50, 1000, 42)
	// Page 1 has higher txnid (43) and 1536 freelist pages = 6 MiB, lastPg = 209715 (~80% of 1 GiB).
	p1 := buildLMDBMetaPage(lmdbMagic, 1, oneGiB, 4096, 36, 1400, 100, 800, 209715, 43)

	metaDir := writeTestMDB(t, p0, p1)
	stats, err := ReadLMDBStats(metaDir)
	if err != nil {
		t.Fatalf("ReadLMDBStats failed: %v", err)
	}

	if stats.TxnID != 43 {
		t.Errorf("TxnID = %d, want 43", stats.TxnID)
	}
	if stats.PageSize != 4096 {
		t.Errorf("PageSize = %d, want 4096", stats.PageSize)
	}
	if stats.FreelistPages != 1536 {
		t.Errorf("FreelistPages = %d, want 1536", stats.FreelistPages)
	}
	wantFreelistBytes := uint64(1536 * 4096)
	if stats.FreelistBytes != wantFreelistBytes {
		t.Errorf("FreelistBytes = %d, want %d", stats.FreelistBytes, wantFreelistBytes)
	}
	wantMapUsed := uint64(209715 * 4096)
	if stats.MapUsedBytes != wantMapUsed {
		t.Errorf("MapUsedBytes = %d, want %d", stats.MapUsedBytes, wantMapUsed)
	}
	if math.Abs(stats.MapUsagePct-80.0) > 0.01 {
		t.Errorf("MapUsagePct = %.4f, want ~80.0", stats.MapUsagePct)
	}
	if stats.FileSizeBytes != 8192 {
		t.Errorf("FileSizeBytes = %d, want 8192", stats.FileSizeBytes)
	}
}

func TestReadLMDBStatsPrefersPage0WhenHigherTxnID(t *testing.T) {
	p0 := buildLMDBMetaPage(lmdbMagic, 1, 1024*1024*1024, 4096, 1, 9, 0, 5, 500, 999)
	p1 := buildLMDBMetaPage(lmdbMagic, 1, 1024*1024*1024, 4096, 50, 500, 0, 200, 600, 998)

	metaDir := writeTestMDB(t, p0, p1)
	stats, err := ReadLMDBStats(metaDir)
	if err != nil {
		t.Fatalf("ReadLMDBStats failed: %v", err)
	}
	if stats.TxnID != 999 || stats.FreelistPages != 10 {
		t.Errorf("got txnid=%d freelist=%d, want txnid=999 freelist=10", stats.TxnID, stats.FreelistPages)
	}
}

func TestReadLMDBStatsFallbackWhenOnePageCorrupt(t *testing.T) {
	bad := buildLMDBMetaPage(0xDEADBEEF, 1, 1024*1024, 4096, 0, 0, 0, 0, 10, 9999)
	good := buildLMDBMetaPage(lmdbMagic, 1, 1024*1024, 4096, 2, 8, 0, 10, 128, 77)

	metaDir := writeTestMDB(t, bad, good)
	stats, err := ReadLMDBStats(metaDir)
	if err != nil {
		t.Fatalf("ReadLMDBStats failed: %v", err)
	}
	if stats.TxnID != 77 || stats.FreelistPages != 10 {
		t.Errorf("got txnid=%d freelist=%d, want 77 / 10", stats.TxnID, stats.FreelistPages)
	}
}

func TestReadLMDBStatsErrorsOnInvalidMagic(t *testing.T) {
	bad0 := buildLMDBMetaPage(0x11111111, 1, 1024, 4096, 0, 0, 0, 0, 0, 1)
	bad1 := buildLMDBMetaPage(0x22222222, 1, 1024, 4096, 0, 0, 0, 0, 0, 2)

	metaDir := writeTestMDB(t, bad0, bad1)
	if _, err := ReadLMDBStats(metaDir); err == nil {
		t.Fatal("expected error when both meta pages have invalid magic")
	}
}
