//go:build linux

package garageHealth

import (
	"fmt"
	"math"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/monobilisim/monokit/common"
	"github.com/monobilisim/monokit/common/healthdb"
	issues "github.com/monobilisim/monokit/common/redmine/issues"
)

const (
	bucketIssuePrefix    = "garage_bucket_"
	pctHysteresisBand    = 1.0
	freelistHysteresisMB = 0.5
	bytesPerMiB          = 1024 * 1024
	bytesPerGiB          = 1024 * 1024 * 1024
	healthDBModule       = "garageHealth"
)

var clusterAlarmKeys = []string{
	"garage_cluster_health",
	"garage_cluster_nodes",
	"garage_cluster_versions",
	"garage_cluster_layout",
	"garage_buckets",
	"garage_multipart_uploads",
}

type alarmEvalScope struct {
	apiFresh               bool
	bucketsFresh           bool
	cachedAPIUnhealthy     bool
	cachedBucketsUnhealthy bool
}

type alarmEvalResult struct {
	apiUnhealthy     bool
	bucketsUnhealthy bool
}

type AlarmSink interface {
	AlarmDown(identifier, service, message string, noInterval bool, interval float64)
	AlarmUp(identifier, service, message string, noInterval bool, upInterval float64)
	ClearAlarmState(service string)
	IssueCheckDown(service, subject, message string)
	IssueCheckUp(service, message string)
	IssueShow(service string) string
	IssueTrackedServices(prefix string) []string
	RedmineDisplayURL() string
	GetState(key string) bool
	SetState(key string, active bool)
	GetCounter(key string) (float64, bool)
	SetCounter(key string, val float64)
}

type defaultAlarmSink struct{}

func (defaultAlarmSink) AlarmDown(identifier, service, message string, noInterval bool, interval float64) {
	if identifier == "" {
		common.AlarmCheckDownWithInterval(service, message, noInterval, "", "", interval)
		return
	}
	common.AlarmCheckDownAsWithInterval(identifier, service, message, noInterval, "", "", interval)
}

func (defaultAlarmSink) AlarmUp(identifier, service, message string, noInterval bool, upInterval float64) {
	if identifier == "" {
		common.AlarmCheckUpWithInterval(service, message, noInterval, upInterval)
		return
	}
	common.AlarmCheckUpAsWithInterval(identifier, service, message, noInterval, upInterval)
}

func (defaultAlarmSink) ClearAlarmState(service string) {
	common.ClearAlarmState(service)
}

func (defaultAlarmSink) IssueCheckDown(service, subject, message string) {
	issues.CheckDown(service, subject, message, false, 0)
}

func (defaultAlarmSink) IssueCheckUp(service, message string) {
	issues.CheckUp(service, message)
}

func (defaultAlarmSink) IssueShow(service string) string {
	return issues.Show(service)
}

func (defaultAlarmSink) IssueTrackedServices(prefix string) []string {
	return issues.TrackedServices(prefix)
}

func (defaultAlarmSink) RedmineDisplayURL() string {
	return common.GetRedmineDisplayUrl()
}

func (defaultAlarmSink) GetState(key string) bool {
	_, _, _, found, err := healthdb.GetJSON(healthDBModule, key)
	return err == nil && found
}

func (defaultAlarmSink) SetState(key string, active bool) {
	if active {
		_ = healthdb.PutJSON(healthDBModule, key, "true", nil, time.Now())
	} else {
		_ = healthdb.Delete(healthDBModule, key)
	}
}

func (defaultAlarmSink) GetCounter(key string) (float64, bool) {
	raw, _, _, found, err := healthdb.GetJSON(healthDBModule, key)
	if err != nil || !found || raw == "" {
		return 0, false
	}
	v, err := strconv.ParseFloat(strings.TrimSpace(raw), 64)
	if err != nil {
		return 0, false
	}
	return v, true
}

func (defaultAlarmSink) SetCounter(key string, val float64) {
	_ = healthdb.PutJSON(healthDBModule, key, strconv.FormatFloat(val, 'f', -1, 64), nil, time.Now())
}

func electLeader(role, selfNodeID string, nodes []NodeResp) (bool, bool, string) {
	isStandalone := len(nodes) == 1
	switch strings.ToLower(strings.TrimSpace(role)) {
	case "leader":
		return true, isStandalone, selfNodeID
	case "local":
		return false, isStandalone, ""
	}

	if isStandalone {
		leaderID := nodes[0].ID
		if leaderID == "" {
			leaderID = selfNodeID
		}
		return true, true, leaderID
	}

	var upIDs []string
	for _, n := range nodes {
		if n.IsUp && n.ID != "" {
			upIDs = append(upIDs, n.ID)
		}
	}
	if len(upIDs) == 0 {
		return false, false, ""
	}
	sort.Strings(upIDs)
	leaderID := upIDs[0]
	return selfNodeID != "" && selfNodeID == leaderID, false, leaderID
}

func resolveClusterAlarmTarget(cfg GarageConfig, data *GarageHealthData) (string, string) {
	if name := strings.TrimSpace(cfg.Garage.ClusterName); name != "" {
		return name, name
	}
	if data.IsStandalone {
		label := common.Config.Identifier
		if label == "" {
			label = data.Hostname
		}
		if label == "" {
			label = "garage"
		}
		return "", label
	}
	return "garage-cluster", "garage-cluster"
}

func thresholdExceeded(val, limit, band float64, wasExceeded bool) bool {
	if val >= limit {
		return true
	}
	return wasExceeded && val >= limit-band
}

func sanitizeKey(s string) string {
	r := strings.NewReplacer("/", "-", " ", "_", ":", "_")
	out := strings.Trim(r.Replace(s), "-")
	if out == "" {
		return "root"
	}
	return out
}

func bucketIssueService(name string) string {
	return bucketIssuePrefix + sanitizeKey(name)
}

func evaluateAlarms(data *GarageHealthData, cfg GarageConfig, sink AlarmSink) {
	evaluateAlarmsWithScope(data, cfg, sink, alarmEvalScope{apiFresh: true, bucketsFresh: true})
}

func evaluateAlarmsWithScope(data *GarageHealthData, cfg GarageConfig, sink AlarmSink, scope alarmEvalScope) alarmEvalResult {
	if sink == nil {
		sink = defaultAlarmSink{}
	}
	enabled := isAlarmEnabled(cfg)
	interval := alarmInterval(cfg)
	upInterval := alarmUpInterval(cfg)
	clusterAlarmID, clusterLabel := resolveClusterAlarmTarget(cfg, data)

	localDown := func(service, msg string, noInterval bool) {
		if enabled {
			sink.AlarmDown("", service, msg, noInterval, interval)
		}
	}
	localUp := func(service, msg string, noInterval bool) {
		if enabled {
			sink.AlarmUp("", service, msg, noInterval, upInterval)
		}
	}
	clusterDown := func(service, msg string, noInterval bool) {
		if enabled {
			sink.AlarmDown(clusterAlarmID, service, msg, noInterval, interval)
		}
	}
	clusterUp := func(service, msg string, noInterval bool) {
		if enabled {
			sink.AlarmUp(clusterAlarmID, service, msg, noInterval, upInterval)
		}
	}

	healthy := true

	if !data.Service.Active {
		healthy = false
		localDown("garage_service", fmt.Sprintf("Garage service (%s) is not active", data.Service.Name), false)
	} else {
		localUp("garage_service", fmt.Sprintf("Garage service (%s) is active", data.Service.Name), false)
	}

	switch data.HealthAPI.Status {
	case "critical":
		healthy = false
		msg := fmt.Sprintf("Garage /health critical: HTTP %d, latency %.1f ms", data.HealthAPI.StatusCode, data.HealthAPI.LatencyMs)
		if data.HealthAPI.Error != "" {
			msg = fmt.Sprintf("Garage /health unreachable: %s", data.HealthAPI.Error)
		}
		localDown("garage_health", msg, false)
	case "warning":
		healthy = false
		localDown("garage_health", fmt.Sprintf("Garage /health latency high: %.1f ms (warn >= %d ms)", data.HealthAPI.LatencyMs, cfg.Garage.Thresholds.HealthWarnMs), false)
	case "ok":
		localUp("garage_health", fmt.Sprintf("Garage /health is healthy (HTTP 200, %.1f ms)", data.HealthAPI.LatencyMs), false)
	}

	if data.LMDB != nil {
		if data.LMDB.Error != "" {
			healthy = false
			localDown("garage_lmdb_freelist", fmt.Sprintf("Garage LMDB read error (%s): %s", data.LMDB.DataPath, data.LMDB.Error), false)
		} else {
			freelistMB := float64(data.LMDB.FreelistBytes) / float64(bytesPerMiB)
			wasFL := sink.GetState("lmdb-freelist")
			flExceeded := thresholdExceeded(freelistMB, cfg.Garage.Thresholds.LMDBFreelistWarnMB, freelistHysteresisMB, wasFL)
			if flExceeded != wasFL {
				sink.SetState("lmdb-freelist", flExceeded)
			}
			if freelistMB >= cfg.Garage.Thresholds.LMDBFreelistCritMB {
				data.LMDB.Status = "critical"
				healthy = false
				localDown("garage_lmdb_freelist", fmt.Sprintf("[CRITICAL] Garage LMDB freelist %.2f MiB (%d pages) >= %.0f MiB", freelistMB, data.LMDB.FreelistPages, cfg.Garage.Thresholds.LMDBFreelistCritMB), false)
			} else if flExceeded {
				data.LMDB.Status = "warning"
				healthy = false
				localDown("garage_lmdb_freelist", fmt.Sprintf("[WARNING] Garage LMDB freelist %.2f MiB (%d pages) >= %.0f MiB", freelistMB, data.LMDB.FreelistPages, cfg.Garage.Thresholds.LMDBFreelistWarnMB), false)
			} else {
				localUp("garage_lmdb_freelist", fmt.Sprintf("Garage LMDB freelist normal: %.2f MiB (%d pages)", freelistMB, data.LMDB.FreelistPages), false)
			}

			wasMap := sink.GetState("lmdb-map")
			mapExceeded := thresholdExceeded(data.LMDB.MapUsagePct, cfg.Garage.Thresholds.LMDBMapWarnPct, pctHysteresisBand, wasMap)
			if mapExceeded != wasMap {
				sink.SetState("lmdb-map", mapExceeded)
			}
			if data.LMDB.MapUsagePct >= cfg.Garage.Thresholds.LMDBMapCritPct {
				data.LMDB.Status = "critical"
				healthy = false
				localDown("garage_lmdb_map", fmt.Sprintf("[CRITICAL] Garage LMDB map usage %.1f%% (%s / %s) >= %.0f%%", data.LMDB.MapUsagePct, common.ConvertBytes(data.LMDB.MapUsedBytes), common.ConvertBytes(data.LMDB.MapSizeBytes), cfg.Garage.Thresholds.LMDBMapCritPct), false)
			} else if mapExceeded {
				if data.LMDB.Status != "critical" {
					data.LMDB.Status = "warning"
				}
				healthy = false
				localDown("garage_lmdb_map", fmt.Sprintf("[WARNING] Garage LMDB map usage %.1f%% (%s / %s) >= %.0f%%", data.LMDB.MapUsagePct, common.ConvertBytes(data.LMDB.MapUsedBytes), common.ConvertBytes(data.LMDB.MapSizeBytes), cfg.Garage.Thresholds.LMDBMapWarnPct), false)
			} else {
				localUp("garage_lmdb_map", fmt.Sprintf("Garage LMDB map usage normal: %.1f%%", data.LMDB.MapUsagePct), false)
			}
		}
	}

	for i := range data.Disks {
		d := &data.Disks[i]
		svc := "garage_disk_" + d.Role + "_" + sanitizeKey(d.Path)
		stateKey := "disk:" + d.Role + ":" + d.Path
		if !d.Accessible {
			healthy = false
			// Immediate alarm so an EIO / XFS shutdown on a single data disk is never delayed.
			localDown(svc, fmt.Sprintf("[CRITICAL] Garage %s directory %s inaccessible: %s", d.Role, d.Path, d.Error), true)
			continue
		}

		warnPct := cfg.Garage.Thresholds.DataDiskWarnPct
		critPct := cfg.Garage.Thresholds.DataDiskCritPct
		if d.Role == "metadata" {
			warnPct = cfg.Garage.Thresholds.MetadataDiskWarnPct
			critPct = cfg.Garage.Thresholds.MetadataDiskCritPct
		}
		wasExceeded := sink.GetState(stateKey)
		exceeded := thresholdExceeded(d.UsedPct, warnPct, pctHysteresisBand, wasExceeded)
		if exceeded != wasExceeded {
			sink.SetState(stateKey, exceeded)
		}

		if d.UsedPct >= critPct {
			d.Status = "critical"
			healthy = false
			localDown(svc, fmt.Sprintf("[CRITICAL] Garage %s disk %s usage %.1f%% (%s used, %s avail) >= %.0f%%", d.Role, d.Path, d.UsedPct, common.ConvertBytes(d.UsedBytes), common.ConvertBytes(d.AvailBytes), critPct), false)
		} else if exceeded {
			d.Status = "warning"
			healthy = false
			localDown(svc, fmt.Sprintf("[WARNING] Garage %s disk %s usage %.1f%% (%s used, %s avail) >= %.0f%%", d.Role, d.Path, d.UsedPct, common.ConvertBytes(d.UsedBytes), common.ConvertBytes(d.AvailBytes), warnPct), false)
		} else {
			d.Status = "ok"
			localUp(svc, fmt.Sprintf("Garage %s disk %s usage normal: %.1f%%", d.Role, d.Path, d.UsedPct), false)
		}
	}

	if data.RPCConn.Error == "" {
		if data.RPCConn.Exceeded {
			healthy = false
			localDown("garage_rpc_conn", fmt.Sprintf("[WARNING] Garage RPC port :%d has %d ESTABLISHED connections (warn >= %d)", data.RPCConn.Port, data.RPCConn.Established, data.RPCConn.WarnThreshold), false)
		} else {
			localUp("garage_rpc_conn", fmt.Sprintf("Garage RPC port :%d connections normal (%d ESTABLISHED)", data.RPCConn.Port, data.RPCConn.Established), false)
		}
	}

	var res alarmEvalResult

	// Medium tier alarms only update when fresh API data was fetched (avoiding false recoveries on cache/backpressure).
	if scope.apiFresh {
		res.apiUnhealthy = evaluateMediumTierAlarms(data, cfg, sink, localDown, localUp, clusterDown, clusterUp)
		if res.apiUnhealthy {
			healthy = false
		}
	} else if scope.cachedAPIUnhealthy {
		res.apiUnhealthy = true
		healthy = false
	}

	// Slow tier bucket alarms and Redmine issues only update when the leader freshly fetched ListBucketsInfo.
	if scope.bucketsFresh && data.IsLeader {
		res.bucketsUnhealthy = evaluateBucketAlarms(data.Buckets, cfg, clusterLabel, enabled, sink, clusterDown, clusterUp)
		if res.bucketsUnhealthy {
			healthy = false
		}
	} else if scope.cachedBucketsUnhealthy && data.IsLeader {
		res.bucketsUnhealthy = true
		healthy = false
	}

	data.IsHealthy = healthy
	return res
}

func evaluateMediumTierAlarms(
	data *GarageHealthData,
	cfg GarageConfig,
	sink AlarmSink,
	localDown, localUp func(service, msg string, noInterval bool),
	clusterDown, clusterUp func(service, msg string, noInterval bool),
) bool {
	hasUnhealthy := false

	if data.AdminAPIError != "" {
		hasUnhealthy = true
		localDown("garage_admin_api", "Garage Admin API error: "+data.AdminAPIError, false)
	} else {
		localUp("garage_admin_api", "Garage Admin API endpoints are reachable", false)
	}

	if data.BlockErrors != nil && data.BlockErrors.Error == "" {
		if data.BlockErrors.Referenced > 0 {
			hasUnhealthy = true
			localDown("garage_block_errors_ref", fmt.Sprintf("[CRITICAL] Garage has %d referenced block error(s) (refcount > 0)", data.BlockErrors.Referenced), false)
		} else {
			localUp("garage_block_errors_ref", "Garage has no referenced block errors", false)
		}

		if cfg.Garage.Thresholds.BlockErrorsUnrefWarn > 0 && data.BlockErrors.Unreferenced >= cfg.Garage.Thresholds.BlockErrorsUnrefWarn {
			hasUnhealthy = true
			localDown("garage_block_errors_unref", fmt.Sprintf("[WARNING] Garage has %d unreferenced block errors (refcount == 0, warn >= %d)", data.BlockErrors.Unreferenced, cfg.Garage.Thresholds.BlockErrorsUnrefWarn), false)
		} else {
			localUp("garage_block_errors_unref", fmt.Sprintf("Garage unreferenced block errors below threshold (%d)", data.BlockErrors.Unreferenced), false)
		}
	}

	if data.Metrics != nil && data.Metrics.Available {
		const corruptionCounterKey = "counter:block_corruption"
		current := data.Metrics.BlockCorruptionCounter
		prev, found := sink.GetCounter(corruptionCounterKey)
		switch {
		case !found:
			// Cumulative counter across process uptime: seed baseline on first read to avoid historical noise.
			sink.SetCounter(corruptionCounterKey, current)
			localUp("garage_block_corruption", fmt.Sprintf("No new Garage block corruptions (counter=%.0f)", current), false)
		case current > prev:
			hasUnhealthy = true
			sink.SetCounter(corruptionCounterKey, current)
			localDown("garage_block_corruption", fmt.Sprintf("[CRITICAL] Garage block corruption counter increased by %.0f (prev=%.0f, current=%.0f)", current-prev, prev, current), true)
		case current < prev:
			sink.SetCounter(corruptionCounterKey, current)
			if current > 0 {
				hasUnhealthy = true
				localDown("garage_block_corruption", fmt.Sprintf("[CRITICAL] Garage block corruption counter increased by %.0f (prev=0, current=%.0f)", current, current), true)
			} else {
				localUp("garage_block_corruption", "No new Garage block corruptions (counter=0)", false)
			}
		default:
			localUp("garage_block_corruption", fmt.Sprintf("No new Garage block corruptions (counter=%.0f)", current), false)
		}
	}

	if data.Workers != nil && data.Workers.Error == "" {
		var workerProblems []string
		consecWarn := cfg.Garage.Thresholds.WorkerConsecutiveErrorsWarn
		if consecWarn <= 0 {
			consecWarn = 5
		}
		for _, ew := range data.Workers.ErrorWorkers {
			if ew.ConsecutiveErrors >= consecWarn {
				workerProblems = append(workerProblems, fmt.Sprintf("%s (consecutive=%d)", ew.Name, ew.ConsecutiveErrors))
			}
		}
		if len(workerProblems) > 0 {
			hasUnhealthy = true
			localDown("garage_workers", "Garage worker errors detected: "+strings.Join(workerProblems, "; "), false)
		} else {
			localUp("garage_workers", "All Garage workers are free of consecutive errors", false)
		}

		if data.Workers.Scrub != nil {
			const scrubCounterKey = "counter:scrub_persistent_errors"
			current := data.Workers.Scrub.PersistentErrors
			prevFloat, found := sink.GetCounter(scrubCounterKey)
			prev := int64(prevFloat)
			switch {
			case !found:
				sink.SetCounter(scrubCounterKey, float64(current))
				localUp("garage_scrub_errors", fmt.Sprintf("No new Garage scrub errors (persistentErrors=%d)", current), false)
			case current > prev:
				hasUnhealthy = true
				sink.SetCounter(scrubCounterKey, float64(current))
				// Immediate alarm (noInterval=true) because advancing the baseline makes the next tick see delta=0.
				localDown("garage_scrub_errors", fmt.Sprintf("[CRITICAL] Garage scrub persistentErrors increased by +%d (%d -> %d)", current-prev, prev, current), true)
			case current < prev:
				sink.SetCounter(scrubCounterKey, float64(current))
				if current > 0 {
					hasUnhealthy = true
					localDown("garage_scrub_errors", fmt.Sprintf("[CRITICAL] Garage scrub persistentErrors increased by +%d (0 -> %d)", current, current), true)
				} else {
					localUp("garage_scrub_errors", "No new Garage scrub errors (persistentErrors=0)", false)
				}
			default:
				localUp("garage_scrub_errors", fmt.Sprintf("No new Garage scrub errors (persistentErrors=%d)", current), false)
			}
		}
	}

	if data.NodeStats != nil && data.NodeStats.Error == "" {
		if cfg.Garage.Thresholds.ResyncQueueWarn > 0 {
			if data.NodeStats.ResyncQueueLen >= cfg.Garage.Thresholds.ResyncQueueWarn {
				hasUnhealthy = true
				localDown("garage_resync_queue", fmt.Sprintf("[WARNING] Garage resync queue length is %d (warn >= %d)", data.NodeStats.ResyncQueueLen, cfg.Garage.Thresholds.ResyncQueueWarn), false)
			} else {
				localUp("garage_resync_queue", fmt.Sprintf("Garage resync queue normal (%d)", data.NodeStats.ResyncQueueLen), false)
			}
		} else {
			sink.ClearAlarmState("garage_resync_queue")
		}
	}

	if !data.IsLeader {
		// Only clear cluster alarm state when leadership was actually resolved, not on a transient GetClusterStatus error.
		canClearCluster := cfg.Garage.ClusterRole == "local" ||
			(data.Cluster != nil && data.Cluster.Error == "" && len(data.Cluster.Nodes) > 0)
		if canClearCluster {
			for _, key := range clusterAlarmKeys {
				sink.ClearAlarmState(key)
			}
		}
		return hasUnhealthy
	}

	if data.Cluster != nil && data.Cluster.Health != nil {
		ch := data.Cluster.Health
		var problems []string
		critical := false
		if ch.Status != "healthy" {
			problems = append(problems, fmt.Sprintf("status=%s", ch.Status))
			if ch.Status == "unavailable" {
				critical = true
			}
		}
		if ch.PartitionsQuorum < ch.Partitions {
			problems = append(problems, fmt.Sprintf("partitionsQuorum=%d/%d", ch.PartitionsQuorum, ch.Partitions))
			critical = true
		}
		if ch.PartitionsAllOk < ch.Partitions {
			problems = append(problems, fmt.Sprintf("partitionsAllOk=%d/%d", ch.PartitionsAllOk, ch.Partitions))
		}
		if ch.StorageNodesUp < ch.StorageNodes {
			problems = append(problems, fmt.Sprintf("storageNodesUp=%d/%d", ch.StorageNodesUp, ch.StorageNodes))
			critical = true
		}

		if len(problems) > 0 {
			hasUnhealthy = true
			level := "WARNING"
			if critical {
				level = "CRITICAL"
			}
			clusterDown("garage_cluster_health", fmt.Sprintf("[%s] Garage cluster unhealthy: %s", level, strings.Join(problems, ", ")), false)
		} else {
			clusterUp("garage_cluster_health", fmt.Sprintf("Garage cluster healthy (%d/%d storage nodes up, %d/%d partitions ok)", ch.StorageNodesUp, ch.StorageNodes, ch.PartitionsAllOk, ch.Partitions), false)
		}
	}

	if data.Cluster != nil && len(data.Cluster.Nodes) > 0 {
		var downNodes []string
		for _, n := range data.Cluster.Nodes {
			if !n.IsUp {
				label := n.Hostname
				if label == "" {
					label = shortNodeID(n.ID)
				}
				if n.LastSeenSecsAgo != nil {
					downNodes = append(downNodes, fmt.Sprintf("%s (last seen %ds ago)", label, *n.LastSeenSecsAgo))
				} else {
					downNodes = append(downNodes, label)
				}
			}
		}
		if len(downNodes) > 0 {
			hasUnhealthy = true
			clusterDown("garage_cluster_nodes", fmt.Sprintf("[CRITICAL] Garage cluster node(s) down: %s", strings.Join(downNodes, ", ")), false)
		} else {
			clusterUp("garage_cluster_nodes", "All Garage cluster nodes are up", false)
		}

		if data.Cluster.VersionMismatch {
			hasUnhealthy = true
			clusterDown("garage_cluster_versions", fmt.Sprintf("[WARNING] Garage version mismatch across nodes: %s", strings.Join(data.Cluster.Versions, ", ")), false)
		} else {
			clusterUp("garage_cluster_versions", "All Garage cluster nodes run the same version", false)
		}
	}

	if data.Cluster != nil && data.Cluster.LayoutVersion > 0 {
		var layoutIssues []string
		if data.Cluster.StagedChanges > 0 {
			layoutIssues = append(layoutIssues, fmt.Sprintf("%d staged role change(s) pending", data.Cluster.StagedChanges))
		}
		if data.Cluster.MinAck > 0 && data.Cluster.MinAck < data.Cluster.LayoutVersion {
			layoutIssues = append(layoutIssues, fmt.Sprintf("layout ack drift (minAck=%d < current=%d)", data.Cluster.MinAck, data.Cluster.LayoutVersion))
		}
		if data.Cluster.DrainingVersions > 0 {
			layoutIssues = append(layoutIssues, fmt.Sprintf("%d draining layout version(s)", data.Cluster.DrainingVersions))
		}
		if len(layoutIssues) > 0 {
			hasUnhealthy = true
			clusterDown("garage_cluster_layout", "[WARNING] Garage cluster layout: "+strings.Join(layoutIssues, "; "), false)
		} else {
			clusterUp("garage_cluster_layout", fmt.Sprintf("Garage cluster layout converged at v%d", data.Cluster.LayoutVersion), false)
		}
	}

	return hasUnhealthy
}

func evaluateBucketAlarms(
	buckets []BucketSummary,
	cfg GarageConfig,
	clusterID string,
	enabled bool,
	sink AlarmSink,
	clusterDown func(service, msg string, noInterval bool),
	clusterUp func(service, msg string, noInterval bool),
) bool {
	// Empty list means API failed or returned no buckets; skip to avoid closing active issues.
	if len(buckets) == 0 {
		return false
	}

	hasUnhealthy := false
	var exceeded []BucketSummary
	var issueLinks []string
	var multipartExceeded []BucketSummary

	current := make(map[string]BucketSummary, len(buckets))
	multipartThreshold := uint64(cfg.Garage.Thresholds.UnfinishedMultipartWarnGB * float64(bytesPerGiB))

	for i := range buckets {
		b := &buckets[i]
		svc := bucketIssueService(b.Name)

		if b.Ignored {
			current[svc] = *b
			continue
		}

		sizeKey := "bucket-size:" + b.Name
		wasSize := sink.GetState(sizeKey)
		if b.MaxSize != nil && *b.MaxSize > 0 {
			b.SizeExceeded = thresholdExceeded(b.SizePct, cfg.Garage.Thresholds.BucketSizeWarnPct, pctHysteresisBand, wasSize)
		} else {
			b.SizeExceeded = false
		}
		if b.SizeExceeded != wasSize {
			sink.SetState(sizeKey, b.SizeExceeded)
		}

		objKey := "bucket-obj:" + b.Name
		wasObj := sink.GetState(objKey)
		if b.MaxObjects != nil && *b.MaxObjects > 0 {
			b.ObjectsExceeded = thresholdExceeded(b.ObjectsPct, cfg.Garage.Thresholds.BucketObjectsWarnPct, pctHysteresisBand, wasObj)
		} else {
			b.ObjectsExceeded = false
		}
		if b.ObjectsExceeded != wasObj {
			sink.SetState(objKey, b.ObjectsExceeded)
		}

		if b.SizeExceeded || b.ObjectsExceeded {
			isCrit := (b.MaxSize != nil && *b.MaxSize > 0 && b.SizePct >= cfg.Garage.Thresholds.BucketSizeCritPct) ||
				(b.MaxObjects != nil && *b.MaxObjects > 0 && b.ObjectsPct >= cfg.Garage.Thresholds.BucketObjectsCritPct)
			if isCrit {
				b.Severity = "CRITICAL"
			} else {
				b.Severity = "WARNING"
			}
			hasUnhealthy = true
			exceeded = append(exceeded, *b)

			if enabled {
				_, tableOnly := createExceededBucketTable([]BucketSummary{*b}, cfg)
				subject := fmt.Sprintf("%s için %s Garage bucket kota kullanımı eşiği aştı (%s)", clusterID, b.Name, b.Severity)
				sink.IssueCheckDown(svc, subject, tableOnly)
				if id := sink.IssueShow(svc); id != "" {
					issueLinks = append(issueLinks, "Redmine Issue ("+b.Name+"): "+sink.RedmineDisplayURL()+"/issues/"+id)
				}
			}
		}

		if multipartThreshold > 0 && b.UnfinishedMultipartBytes >= multipartThreshold {
			b.MultipartExceeded = true
			hasUnhealthy = true
			multipartExceeded = append(multipartExceeded, *b)
		}

		current[svc] = *b
	}

	if enabled {
		for _, svc := range sink.IssueTrackedServices(bucketIssuePrefix) {
			b, ok := current[svc]
			switch {
			case !ok:
				name := strings.TrimPrefix(svc, bucketIssuePrefix)
				sink.IssueCheckUp(svc, clusterID+" için "+name+" Garage bucket'ı artık mevcut değil, kapatılıyor.")
			case b.Ignored:
				sink.IssueCheckUp(svc, clusterID+" için "+b.Name+" Garage bucket'ı hariç tutulduğu için kapatılıyor.")
			case !b.SizeExceeded && !b.ObjectsExceeded:
				sink.IssueCheckUp(svc, clusterID+" için "+b.Name+" Garage bucket kota kullanımı eşik altına indi, kapatılıyor.")
			}
		}
	}

	if len(exceeded) > 0 {
		fullMsg, _ := createExceededBucketTable(exceeded, cfg)
		if len(issueLinks) > 0 {
			fullMsg += "\n\n" + strings.Join(issueLinks, "\n")
		}
		clusterDown("garage_buckets", fullMsg, false)
	} else {
		clusterUp("garage_buckets", "All Garage buckets are within configured quota thresholds.", false)
	}

	if len(multipartExceeded) > 0 {
		var rows [][]string
		for _, b := range multipartExceeded {
			rows = append(rows, []string{
				b.Name,
				strconv.FormatUint(b.UnfinishedMultipartUploads, 10),
				common.ConvertBytes(b.UnfinishedMultipartBytes),
			})
		}
		tbl := renderMarkdownTable([]string{"BUCKET", "UPLOADS", "UNFINISHED BYTES"}, rows)
		msg := fmt.Sprintf("Garage unfinished multipart uploads exceeded %.0f GiB:\n\n%s", cfg.Garage.Thresholds.UnfinishedMultipartWarnGB, tbl)
		clusterDown("garage_multipart_uploads", msg, false)
	} else {
		clusterUp("garage_multipart_uploads", "Garage unfinished multipart uploads are within threshold.", false)
	}

	return hasUnhealthy
}

func createExceededBucketTable(exceeded []BucketSummary, cfg GarageConfig) (string, string) {
	var rows [][]string
	for _, b := range exceeded {
		sizeQuota := "-"
		sizePct := "-"
		if b.MaxSize != nil && *b.MaxSize > 0 {
			sizeQuota = common.ConvertBytes(*b.MaxSize)
			sizePct = strconv.FormatFloat(math.Floor(b.SizePct), 'f', 0, 64) + "%"
		}
		objPct := "-"
		if b.MaxObjects != nil && *b.MaxObjects > 0 {
			objPct = strconv.FormatFloat(math.Floor(b.ObjectsPct), 'f', 0, 64) + "%"
		}
		rows = append(rows, []string{
			b.Name,
			common.ConvertBytes(b.Bytes),
			sizeQuota,
			sizePct,
			strconv.FormatUint(b.Objects, 10),
			objPct,
			b.Severity,
		})
	}
	tableOnly := renderMarkdownTable([]string{"BUCKET", "USED", "QUOTA", "SIZE%", "OBJECTS", "OBJ%", "LEVEL"}, rows)
	fullMsg := fmt.Sprintf("Garage bucket quota usage exceeded thresholds (size %.0f%%/%.0f%%, objects %.0f%%/%.0f%%):\n\n%s",
		cfg.Garage.Thresholds.BucketSizeWarnPct,
		cfg.Garage.Thresholds.BucketSizeCritPct,
		cfg.Garage.Thresholds.BucketObjectsWarnPct,
		cfg.Garage.Thresholds.BucketObjectsCritPct,
		tableOnly,
	)
	return fullMsg, tableOnly
}

func renderMarkdownTable(headers []string, rows [][]string) string {
	colCount := len(headers)
	widths := make([]int, colCount)
	for i, h := range headers {
		widths[i] = utf8.RuneCountInString(h)
	}
	for _, row := range rows {
		for i := 0; i < colCount && i < len(row); i++ {
			if l := utf8.RuneCountInString(row[i]); l > widths[i] {
				widths[i] = l
			}
		}
	}
	pad := func(s string, width int) string {
		diff := width - utf8.RuneCountInString(s)
		if diff <= 0 {
			return s
		}
		return s + strings.Repeat(" ", diff)
	}

	var sb strings.Builder
	sb.WriteString("| ")
	for i, h := range headers {
		sb.WriteString(pad(h, widths[i]))
		sb.WriteString(" | ")
	}
	sb.WriteString("\n| ")
	for i := range headers {
		sb.WriteString(strings.Repeat("-", widths[i]))
		sb.WriteString(" | ")
	}
	for _, row := range rows {
		sb.WriteString("\n| ")
		for i := 0; i < colCount; i++ {
			cell := ""
			if i < len(row) {
				cell = row[i]
			}
			sb.WriteString(pad(cell, widths[i]))
			sb.WriteString(" | ")
		}
	}
	return sb.String()
}

func shortNodeID(id string) string {
	if len(id) > 16 {
		return id[:16]
	}
	return id
}
