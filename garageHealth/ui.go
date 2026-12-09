//go:build linux

package garageHealth

import (
	"fmt"
	"strings"
	"time"

	"github.com/monobilisim/monokit/common"
)

func formatCacheSuffix(cached bool, cachedAt *time.Time, checkedAt time.Time) string {
	if !cached {
		return ""
	}
	if cachedAt == nil || cachedAt.IsZero() {
		return " (cached)"
	}
	now := checkedAt
	if now.IsZero() {
		now = time.Now()
	}
	age := now.Sub(*cachedAt)
	if age < 0 {
		age = 0
	}
	if age < time.Minute {
		return " (cached <1m ago)"
	}
	return fmt.Sprintf(" (cached %dm ago)", int(age.Minutes()))
}

func (g *GarageHealthData) RenderCompact() string {
	var sb strings.Builder

	sb.WriteString(common.SectionTitle("Garage Node"))
	sb.WriteString("\n")
	svcState := "active"
	if !g.Service.Active {
		svcState = "inactive"
	}
	sb.WriteString(common.SimpleStatusListItem(g.Service.Name, svcState, g.Service.Active))
	sb.WriteString("\n")

	healthValue := fmt.Sprintf("HTTP %d (%.1f ms)", g.HealthAPI.StatusCode, g.HealthAPI.LatencyMs)
	if g.HealthAPI.Error != "" {
		healthValue = g.HealthAPI.Error
	}
	sb.WriteString(common.SimpleStatusListItem("Admin /health", healthValue, g.HealthAPI.Status == "ok"))
	sb.WriteString("\n")

	if g.APIBackpressure {
		sb.WriteString(common.SimpleStatusListItem("Admin API", "skipped (backpressure)", false))
		sb.WriteString("\n")
	} else if g.AdminAPIError != "" {
		sb.WriteString(common.SimpleStatusListItem("Admin API", g.AdminAPIError, false))
		sb.WriteString("\n")
	}

	if g.GarageVersion != "" {
		sb.WriteString(common.SimpleStatusListItem("Version", g.GarageVersion, true))
		sb.WriteString("\n")
	}
	if g.NodeID != "" {
		roleLabel := "follower"
		if g.IsStandalone {
			roleLabel = "standalone"
		} else if g.IsLeader {
			roleLabel = "leader"
		}
		sb.WriteString(common.SimpleStatusListItem("Node / Role", fmt.Sprintf("%s (%s, mode=%s)", shortNodeID(g.NodeID), roleLabel, g.ClusterRole), true))
		sb.WriteString("\n")
	}

	rpcVal := fmt.Sprintf("%d established (warn %d)", g.RPCConn.Established, g.RPCConn.WarnThreshold)
	if g.RPCConn.Error != "" {
		rpcVal = g.RPCConn.Error
	}
	sb.WriteString(common.SimpleStatusListItem(fmt.Sprintf("RPC :%d", g.RPCConn.Port), rpcVal, !g.RPCConn.Exceeded && g.RPCConn.Error == ""))
	sb.WriteString("\n")

	if g.LMDB != nil {
		sb.WriteString("\n")
		sb.WriteString(common.SectionTitle("LMDB Metadata"))
		sb.WriteString("\n")
		if g.LMDB.Error != "" {
			sb.WriteString(common.SimpleStatusListItem("data.mdb", g.LMDB.Error, false))
			sb.WriteString("\n")
		} else {
			flMB := float64(g.LMDB.FreelistBytes) / float64(bytesPerMiB)
			flOK := g.LMDB.Status == "ok"
			sb.WriteString(common.SimpleStatusListItem("Freelist", fmt.Sprintf("%.2f MiB (%d pages, txnid %d)", flMB, g.LMDB.FreelistPages, g.LMDB.TxnID), flOK))
			sb.WriteString("\n")
			sb.WriteString(common.SimpleStatusListItem("Map Usage", fmt.Sprintf("%.1f%% (%s / %s, file %s)", g.LMDB.MapUsagePct, common.ConvertBytes(g.LMDB.MapUsedBytes), common.ConvertBytes(g.LMDB.MapSizeBytes), common.ConvertBytes(g.LMDB.FileSizeBytes)), g.LMDB.Status == "ok"))
			sb.WriteString("\n")
		}
	}

	if len(g.Disks) > 0 {
		sb.WriteString("\n")
		sb.WriteString(common.SectionTitle("Storage Directories"))
		sb.WriteString("\n")
		for _, d := range g.Disks {
			label := fmt.Sprintf("[%s] %s", d.Role, d.Path)
			if !d.Accessible {
				sb.WriteString(common.SimpleStatusListItem(label, "INACCESSIBLE: "+d.Error, false))
			} else {
				sb.WriteString(common.SimpleStatusListItem(label, fmt.Sprintf("%.1f%% (%s / %s, avail %s)", d.UsedPct, common.ConvertBytes(d.UsedBytes), common.ConvertBytes(d.TotalBytes), common.ConvertBytes(d.AvailBytes)), d.Status == "ok"))
			}
			sb.WriteString("\n")
		}
	}

	apiSuffix := formatCacheSuffix(g.APICached, g.APICachedAt, g.checkedAt)

	if g.Cluster != nil && (g.Cluster.Health != nil || g.Cluster.Error != "") {
		sb.WriteString("\n")
		sb.WriteString(common.SectionTitle("Cluster Health" + apiSuffix))
		sb.WriteString("\n")
		if g.Cluster.Error != "" {
			sb.WriteString(common.SimpleStatusListItem("Cluster Status", g.Cluster.Error, false))
			sb.WriteString("\n")
		}
		if g.Cluster.Health != nil {
			ch := g.Cluster.Health
			sb.WriteString(common.SimpleStatusListItem("Status", ch.Status, ch.Status == "healthy"))
			sb.WriteString("\n")
			sb.WriteString(common.SimpleStatusListItem("Storage Nodes", fmt.Sprintf("%d / %d up (connected %d/%d)", ch.StorageNodesUp, ch.StorageNodes, ch.ConnectedNodes, ch.KnownNodes), ch.StorageNodesUp == ch.StorageNodes))
			sb.WriteString("\n")
			sb.WriteString(common.SimpleStatusListItem("Partitions", fmt.Sprintf("quorum %d/%d, allOk %d/%d", ch.PartitionsQuorum, ch.Partitions, ch.PartitionsAllOk, ch.Partitions), ch.PartitionsQuorum == ch.Partitions && ch.PartitionsAllOk == ch.Partitions))
			sb.WriteString("\n")
			layoutOK := g.Cluster.StagedChanges == 0 && (g.Cluster.MinAck == 0 || g.Cluster.MinAck >= g.Cluster.LayoutVersion) && g.Cluster.DrainingVersions == 0
			layoutVal := fmt.Sprintf("v%d (minAck v%d, staged %d, draining %d)", g.Cluster.LayoutVersion, g.Cluster.MinAck, g.Cluster.StagedChanges, g.Cluster.DrainingVersions)
			if !g.IsLeader && g.Cluster.MinAck == 0 && g.Cluster.StagedChanges == 0 && g.Cluster.DrainingVersions == 0 {
				layoutVal = fmt.Sprintf("v%d", g.Cluster.LayoutVersion)
			}
			sb.WriteString(common.SimpleStatusListItem("Layout", layoutVal, layoutOK))
			sb.WriteString("\n")

			for _, n := range g.Cluster.Nodes {
				name := n.Hostname
				if name == "" {
					name = shortNodeID(n.ID)
				}
				state := "up"
				if !n.IsUp {
					state = "down"
				} else if n.Draining {
					state = "draining"
				}
				var details []string
				if n.GarageVersion != "" {
					details = append(details, n.GarageVersion)
				}
				if n.DataUsedPct != nil {
					details = append(details, fmt.Sprintf("data %.1f%%", *n.DataUsedPct))
				}
				if n.MetaUsedPct != nil {
					details = append(details, fmt.Sprintf("meta %.1f%%", *n.MetaUsedPct))
				}
				val := state
				if len(details) > 0 {
					val = fmt.Sprintf("%s (%s)", state, strings.Join(details, ", "))
				}
				sb.WriteString(common.SimpleStatusListItem("  Node "+name, val, n.IsUp && !n.Draining))
				sb.WriteString("\n")
			}
		}
	}

	if len(g.Buckets) > 0 {
		bucketSuffix := formatCacheSuffix(g.BucketsCached, g.BucketsCachedAt, g.checkedAt)
		sb.WriteString("\n")
		sb.WriteString(common.SectionTitle(fmt.Sprintf("Buckets (%d)%s", len(g.Buckets), bucketSuffix)))
		sb.WriteString("\n")
		for _, b := range g.Buckets {
			quotaInfo := common.ConvertBytes(b.Bytes)
			if b.MaxSize != nil && *b.MaxSize > 0 {
				quotaInfo = fmt.Sprintf("%s / %s (%.1f%%)", common.ConvertBytes(b.Bytes), common.ConvertBytes(*b.MaxSize), b.SizePct)
			}
			extra := fmt.Sprintf("%d objs", b.Objects)
			if b.MaxObjects != nil && *b.MaxObjects > 0 {
				extra = fmt.Sprintf("%d / %d objs (%.1f%%)", b.Objects, *b.MaxObjects, b.ObjectsPct)
			}
			if b.UnfinishedMultipartBytes > 0 {
				extra += fmt.Sprintf(", mpu %s", common.ConvertBytes(b.UnfinishedMultipartBytes))
			}
			if b.Ignored {
				extra += ", ignored"
			}
			sb.WriteString(common.SimpleStatusListItem(b.Name, fmt.Sprintf("%s [%s]", quotaInfo, extra), !b.SizeExceeded && !b.ObjectsExceeded && !b.MultipartExceeded))
			sb.WriteString("\n")
		}
	}

	if g.BlockErrors != nil || g.Workers != nil || g.NodeStats != nil || (g.Metrics != nil && g.Metrics.Available) {
		sb.WriteString("\n")
		sb.WriteString(common.SectionTitle("Blocks, Workers & Queues" + apiSuffix))
		sb.WriteString("\n")
		if g.BlockErrors != nil {
			if g.BlockErrors.Error != "" {
				sb.WriteString(common.SimpleStatusListItem("Block Errors", g.BlockErrors.Error, false))
			} else {
				sb.WriteString(common.SimpleStatusListItem("Block Errors", fmt.Sprintf("total %d (referenced %d, unreferenced %d)", g.BlockErrors.Total, g.BlockErrors.Referenced, g.BlockErrors.Unreferenced), g.BlockErrors.Referenced == 0))
			}
			sb.WriteString("\n")
		}
		if g.NodeStats != nil {
			if g.NodeStats.Error != "" {
				sb.WriteString(common.SimpleStatusListItem("Resync / GC", g.NodeStats.Error, false))
			} else {
				sb.WriteString(common.SimpleStatusListItem("Resync / GC", fmt.Sprintf("resync %d (errs %d), gc %d, merkle %d", g.NodeStats.ResyncQueueLen, g.NodeStats.ResyncErrors, g.NodeStats.GCQueueLen, g.NodeStats.MerkleQueueLen), true))
			}
			sb.WriteString("\n")
		}
		if g.Workers != nil {
			if g.Workers.Error != "" {
				sb.WriteString(common.SimpleStatusListItem("Workers", g.Workers.Error, false))
				sb.WriteString("\n")
			} else {
				sb.WriteString(common.SimpleStatusListItem("Workers", fmt.Sprintf("%d total, %d busy, %d with errors", g.Workers.Total, g.Workers.Busy, len(g.Workers.ErrorWorkers)), len(g.Workers.ErrorWorkers) == 0))
				sb.WriteString("\n")
				if g.Workers.Scrub != nil {
					scrubVal := fmt.Sprintf("%s (persistentErrors %d)", g.Workers.Scrub.State, g.Workers.Scrub.PersistentErrors)
					if g.Workers.Scrub.Progress != "" {
						scrubVal += " " + g.Workers.Scrub.Progress
					}
					sb.WriteString(common.SimpleStatusListItem("Scrub Worker", scrubVal, g.Workers.Scrub.PersistentErrors == 0))
					sb.WriteString("\n")
				}
			}
		}
		if g.Metrics != nil && g.Metrics.Available {
			sb.WriteString(common.SimpleStatusListItem("Block Corruption", fmt.Sprintf("%.0f", g.Metrics.BlockCorruptionCounter), g.Metrics.BlockCorruptionCounter == 0))
			sb.WriteString("\n")
			if g.Metrics.HasRAMBufferMetric {
				sb.WriteString(common.SimpleStatusListItem("RAM Buffer Free", fmt.Sprintf("%.0f KiB", g.Metrics.BlockRAMBufferFreeKB), true))
				sb.WriteString("\n")
			}
		}
	}

	return sb.String()
}

func (g *GarageHealthData) RenderAll() string {
	return RenderGarageHealthCLI(g, common.MonokitVersion)
}

func RenderGarageHealthCLI(healthData *GarageHealthData, monokitVersion string) string {
	if healthData == nil {
		return ""
	}
	ver := monokitVersion
	if ver == "" {
		ver = healthData.Version
	}
	title := fmt.Sprintf("monokit garageHealth v%s - %s", ver, healthData.LastChecked)
	return common.DisplayBox(title, healthData.RenderCompact())
}
