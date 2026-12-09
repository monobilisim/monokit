//go:build linux

package garageHealth

import (
	"encoding/binary"
	"fmt"
	"os"
	"path/filepath"
)

const (
	lmdbMagic        = uint32(0xBEEFC0DE)
	lmdbMetaReadSize = 160
	lmdbDefaultPage  = uint32(4096)
)

type lmdbMetaPage struct {
	version         uint32
	mapSize         uint64
	pageSize        uint32
	freelistBranch  uint64
	freelistLeaf    uint64
	freelistOverflw uint64
	freelistEntries uint64
	lastPage        uint64
	txnID           uint64
}

// ReadLMDBStats reads meta pages 0 and 1 directly with ReadAt to avoid mdb_stat version mismatch and locking.
func ReadLMDBStats(metadataDir string) (*LMDBStats, error) {
	dataPath := filepath.Join(metadataDir, "db.lmdb", "data.mdb")
	return readLMDBStatsFromFile(dataPath)
}

func readLMDBStatsFromFile(dataPath string) (*LMDBStats, error) {
	stats := &LMDBStats{DataPath: dataPath}

	f, err := os.Open(dataPath)
	if err != nil {
		stats.Error = err.Error()
		stats.Status = "error"
		return stats, fmt.Errorf("open %s: %w", dataPath, err)
	}
	defer f.Close()

	fi, err := f.Stat()
	if err != nil {
		stats.Error = err.Error()
		stats.Status = "error"
		return stats, fmt.Errorf("stat %s: %w", dataPath, err)
	}
	stats.FileSizeBytes = uint64(fi.Size())

	buf0 := make([]byte, lmdbMetaReadSize)
	n0, err0 := f.ReadAt(buf0, 0)
	meta0, ok0 := parseLMDBMeta(buf0[:n0])

	pageSize := lmdbDefaultPage
	if ok0 && isValidLMDBPageSize(meta0.pageSize) {
		pageSize = meta0.pageSize
	} else if ps := os.Getpagesize(); ps > 0 && isValidLMDBPageSize(uint32(ps)) {
		pageSize = uint32(ps)
	}

	buf1 := make([]byte, lmdbMetaReadSize)
	n1, err1 := f.ReadAt(buf1, int64(pageSize))
	meta1, ok1 := parseLMDBMeta(buf1[:n1])

	var chosen lmdbMetaPage
	switch {
	case ok0 && ok1:
		if meta1.txnID > meta0.txnID {
			chosen = meta1
		} else {
			chosen = meta0
		}
	case ok0:
		chosen = meta0
	case ok1:
		chosen = meta1
	default:
		errMsg := fmt.Sprintf("no valid LMDB meta page in %s (read0=%v, read1=%v)", dataPath, err0, err1)
		stats.Error = errMsg
		stats.Status = "error"
		return stats, fmt.Errorf("%s", errMsg)
	}

	ps := chosen.pageSize
	if !isValidLMDBPageSize(ps) {
		ps = pageSize
	}

	freelistPages := chosen.freelistBranch + chosen.freelistLeaf + chosen.freelistOverflw
	freelistBytes := freelistPages * uint64(ps)
	mapUsedBytes := chosen.lastPage * uint64(ps)
	var mapUsagePct float64
	if chosen.mapSize > 0 {
		mapUsagePct = float64(mapUsedBytes) / float64(chosen.mapSize) * 100
	}

	stats.PageSize = ps
	stats.MetaVersion = chosen.version
	stats.MapSizeBytes = chosen.mapSize
	stats.MapUsedBytes = mapUsedBytes
	stats.MapUsagePct = mapUsagePct
	stats.FreelistPages = freelistPages
	stats.FreelistBytes = freelistBytes
	stats.FreelistEntries = chosen.freelistEntries
	stats.TxnID = chosen.txnID
	stats.Status = "ok"
	return stats, nil
}

func parseLMDBMeta(buf []byte) (lmdbMetaPage, bool) {
	if len(buf) < 152 {
		return lmdbMetaPage{}, false
	}
	magic := binary.LittleEndian.Uint32(buf[16:20])
	if magic != lmdbMagic {
		return lmdbMetaPage{}, false
	}
	return lmdbMetaPage{
		version:         binary.LittleEndian.Uint32(buf[20:24]),
		mapSize:         binary.LittleEndian.Uint64(buf[32:40]),
		pageSize:        binary.LittleEndian.Uint32(buf[40:44]),
		freelistBranch:  binary.LittleEndian.Uint64(buf[48:56]),
		freelistLeaf:    binary.LittleEndian.Uint64(buf[56:64]),
		freelistOverflw: binary.LittleEndian.Uint64(buf[64:72]),
		freelistEntries: binary.LittleEndian.Uint64(buf[72:80]),
		lastPage:        binary.LittleEndian.Uint64(buf[136:144]),
		txnID:           binary.LittleEndian.Uint64(buf[144:152]),
	}, true
}

func isValidLMDBPageSize(ps uint32) bool {
	return ps >= 1024 && ps <= 65536 && (ps&(ps-1)) == 0
}
