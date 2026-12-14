//go:build linux

package garageHealth

import (
	"encoding/json"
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
	freelistHysteresisMB = 1.0
	bytesPerMiB          = 1024 * 1024
	bytesPerGiB          = 1024 * 1024 * 1024
	healthDBModule       = "garageHealth"
)

var clusterAlarmKeys = []string{
	"garage_cluster_health",
	"garage_buckets",
}

// Retired keys are cleared on upgrade so stale rows in health.db cannot linger.
var retiredAlarmKeys = []string{
	"garage_cluster_nodes",
	"garage_cluster_versions",
	"garage_cluster_layout",
	"garage_multipart_uploads",
	"garage_block_errors_unref",
	"garage_block_corruption",
	"garage_scrub_errors",
	"garage_workers",
	"garage_rpc_conn",
	"garage_resync_queue",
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
	AlarmLocked(service string) bool
	DeliveryEnabled() bool
	ClearAlarmState(service string)
	IssueCheckDown(service, subject, message string)
	IssueCheckDownOnIncrease(service, subject, createMessage, updateMessage, partition string, currentPct float64)
	IssueLastReportedPercent(service, partition string) (float64, bool)
	IssueClearPercentTracking(service string)
	IssueCheckUp(service, message string)
	IssueShow(service string) string
	IssueTrackedServices(prefix string) []string
	RedmineDisplayURL() string
	GetState(key string) bool
	SetState(key string, active bool)
	GetCounter(key string) (float64, bool)
	GetJSON(key string) (string, bool)
	SetJSON(key, val string)
	DeleteKey(key string)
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

func (defaultAlarmSink) AlarmLocked(service string) bool {
	return common.AlarmLocked(service)
}

func (defaultAlarmSink) DeliveryEnabled() bool {
	if !common.Config.Alarm.Enabled {
		return false
	}
	for _, u := range common.Config.Alarm.Webhook_urls {
		if strings.TrimSpace(u) != "" {
			return true
		}
	}
	return common.Config.Alarm.SMTP.Enabled
}

func (defaultAlarmSink) ClearAlarmState(service string) {
	common.ClearAlarmState(service)
}

func (defaultAlarmSink) IssueCheckDown(service, subject, message string) {
	issues.CheckDown(service, subject, message, false, 0)
}

func (defaultAlarmSink) IssueCheckDownOnIncrease(service, subject, createMessage, updateMessage, partition string, currentPct float64) {
	issues.CheckDownOnIncrease(service, subject, createMessage, updateMessage, partition, currentPct)
}

func (defaultAlarmSink) IssueLastReportedPercent(service, partition string) (float64, bool) {
	return issues.LastReportedPercent(service, partition)
}

func (defaultAlarmSink) IssueClearPercentTracking(service string) {
	issues.ClearAllPercentTracking(service)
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

func (defaultAlarmSink) GetJSON(key string) (string, bool) {
	raw, _, _, found, err := healthdb.GetJSON(healthDBModule, key)
	if err != nil || !found || raw == "" {
		return "", false
	}
	return raw, true
}

func (defaultAlarmSink) SetJSON(key, val string) {
	_ = healthdb.PutJSON(healthDBModule, key, val, nil, time.Now())
}

func (defaultAlarmSink) DeleteKey(key string) {
	_ = healthdb.Delete(healthDBModule, key)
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

	var storageUpIDs []string
	var fallbackUpIDs []string
	for _, n := range nodes {
		if !n.IsUp || n.ID == "" {
			continue
		}
		if n.isStorageNode() {
			storageUpIDs = append(storageUpIDs, n.ID)
		} else {
			fallbackUpIDs = append(fallbackUpIDs, n.ID)
		}
	}
	candidates := storageUpIDs
	if len(candidates) == 0 {
		candidates = fallbackUpIDs
	}
	if len(candidates) == 0 {
		return false, false, ""
	}
	sort.Strings(candidates)
	leaderID := candidates[0]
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

	for _, key := range retiredAlarmKeys {
		sink.ClearAlarmState(key)
	}

	if !data.Service.Active {
		healthy = false
		localDown("garage_service", fmt.Sprintf("Garage service (%s) is not active", data.Service.Name), false)
		// Suppress /health while systemd service is stopped so operators only get garage_service.
		sink.ClearAlarmState("garage_health")
	} else {
		localUp("garage_service", fmt.Sprintf("Garage service (%s) is active", data.Service.Name), false)

		if data.HealthAPI.Status == "critical" {
			healthy = false
			msg := fmt.Sprintf("Garage /health critical: HTTP %d, latency %.1f ms", data.HealthAPI.StatusCode, data.HealthAPI.LatencyMs)
			if data.HealthAPI.Error != "" {
				msg = fmt.Sprintf("Garage /health unreachable: %s", data.HealthAPI.Error)
			}
			localDown("garage_health", msg, false)
		} else if data.HealthAPI.Status == "ok" || data.HealthAPI.Status == "warning" {
			localUp("garage_health", fmt.Sprintf("Garage /health is healthy (HTTP %d, %.1f ms)", data.HealthAPI.StatusCode, data.HealthAPI.LatencyMs), false)
		}
	}

	if data.LMDB != nil {
		if data.LMDB.Error != "" {
			healthy = false
			localDown("garage_lmdb_freelist", fmt.Sprintf("Garage LMDB read error (%s): %s", data.LMDB.DataPath, data.LMDB.Error), false)
		} else {
			freelistMB := float64(data.LMDB.FreelistBytes) / float64(bytesPerMiB)
			wasFL := sink.GetState("lmdb-freelist")
			flExceeded := thresholdExceeded(freelistMB, cfg.Garage.Thresholds.LMDBFreelistCritMB, freelistHysteresisMB, wasFL)
			if flExceeded != wasFL {
				sink.SetState("lmdb-freelist", flExceeded)
			}
			if flExceeded {
				data.LMDB.Status = "critical"
				healthy = false
				localDown("garage_lmdb_freelist", fmt.Sprintf("[CRITICAL] Garage LMDB freelist %.2f MiB (%d pages) >= %.0f MiB", freelistMB, data.LMDB.FreelistPages, cfg.Garage.Thresholds.LMDBFreelistCritMB), false)
			} else {
				if freelistMB >= cfg.Garage.Thresholds.LMDBFreelistWarnMB {
					data.LMDB.Status = "warning"
				}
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

	// Disk fullness is covered by osHealth; garageHealth only alarms on directory inaccessibility (EIO).
	for i := range data.Disks {
		d := &data.Disks[i]
		svc := "garage_disk_" + d.Role + "_" + sanitizeKey(d.Path)
		if !d.Accessible {
			healthy = false
			// interval=0 fires immediately on first EIO and locks via common/alarm instead of re-sending every minute.
			if enabled {
				sink.AlarmDown("", svc, fmt.Sprintf("[CRITICAL] Garage %s directory %s inaccessible: %s", d.Role, d.Path, d.Error), false, 0)
			}
		} else {
			localUp(svc, fmt.Sprintf("Garage %s directory %s is accessible", d.Role, d.Path), false)
		}
	}

	var res alarmEvalResult
	now := data.checkedAt
	if now.IsZero() {
		now = time.Now()
	}

	// Medium tier alarms only update when fresh API data was fetched (avoiding false recoveries on cache/backpressure).
	if scope.apiFresh {
		res.apiUnhealthy = evaluateMediumTierAlarms(data, cfg, enabled, now, sink, localDown, localUp, clusterDown, clusterUp)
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

const (
	blockIntegrityService     = "garage_block_integrity"
	blockErrorsRefService     = "garage_block_errors_ref"
	blockIntegrityStateKey    = "incident:block_integrity"
	blockErrorsRefStateKey    = "incident:block_errors_ref"
	clusterHealthLevelKey     = "state:cluster_health_level"
	legacyCorruptionCountKey  = "counter:block_corruption"
	legacyScrubCountKey       = "counter:scrub_persistent_errors"
	legacyBlockErrRefCountKey = "counter:block_errors_ref"
)

type blockIntegrityState struct {
	HasCorruption      bool      `json:"has_corruption,omitempty"`
	LastCorr           float64   `json:"last_corr,omitempty"`
	HasScrub           bool      `json:"has_scrub,omitempty"`
	LastScrub          int64     `json:"last_scrub,omitempty"`
	Active             bool      `json:"active,omitempty"`
	IncidentStart      time.Time `json:"incident_start,omitempty"`
	LastIncAt          time.Time `json:"last_inc_at,omitempty"`
	LastNotifiedAt     time.Time `json:"last_notified_at,omitempty"`
	EscalatedCritical  bool      `json:"escalated_critical,omitempty"`
	TotalCorrDelta     float64   `json:"total_corr_delta,omitempty"`
	TotalScrubDelta    int64     `json:"total_scrub_delta,omitempty"`
	PendingCorrDelta   float64   `json:"pending_corr_delta,omitempty"`
	PendingScrubDelta  int64     `json:"pending_scrub_delta,omitempty"`
	PendingCorrRestart bool      `json:"pending_corr_restart,omitempty"`
	NotifiedCorr       float64   `json:"notified_corr,omitempty"`
	HasNotifiedCorr    bool      `json:"has_notified_corr,omitempty"`
	NotifiedScrub      int64     `json:"notified_scrub,omitempty"`
	HasNotifiedScrub   bool      `json:"has_notified_scrub,omitempty"`
}

type blockErrorsRefState struct {
	HasBaseline    bool      `json:"has_baseline,omitempty"`
	LastCount      int       `json:"last_count,omitempty"`
	NotifiedCount  int       `json:"notified_count,omitempty"`
	Active         bool      `json:"active,omitempty"`
	IncidentStart  time.Time `json:"incident_start,omitempty"`
	LastIncAt      time.Time `json:"last_inc_at,omitempty"`
	LastNotifiedAt time.Time `json:"last_notified_at,omitempty"`
	TotalDelta     int       `json:"total_delta,omitempty"`
	PendingDelta   int       `json:"pending_delta,omitempty"`
}

func counterDigestMinutes(cfg GarageConfig) int {
	if cfg.Garage.Thresholds.CounterDigestMinutes > 0 {
		return cfg.Garage.Thresholds.CounterDigestMinutes
	}
	return 60
}

func counterQuietRecoveryMinutes(cfg GarageConfig) int {
	if cfg.Garage.Thresholds.CounterQuietRecoveryMinutes > 0 {
		return cfg.Garage.Thresholds.CounterQuietRecoveryMinutes
	}
	return 60
}

func counterBurstCrit(cfg GarageConfig) int64 {
	if cfg.Garage.Thresholds.CounterBurstCrit > 0 {
		return cfg.Garage.Thresholds.CounterBurstCrit
	}
	return 10
}

func loadBlockIntegrityState(sink AlarmSink) (blockIntegrityState, []string) {
	var st blockIntegrityState
	if raw, ok := sink.GetJSON(blockIntegrityStateKey); ok {
		if err := json.Unmarshal([]byte(raw), &st); err == nil {
			return st, nil
		}
	}
	var migrated []string
	if prev, ok := sink.GetCounter(legacyCorruptionCountKey); ok {
		st.HasCorruption = true
		st.LastCorr = prev
		st.NotifiedCorr = prev
		st.HasNotifiedCorr = true
		migrated = append(migrated, legacyCorruptionCountKey)
	}
	if prev, ok := sink.GetCounter(legacyScrubCountKey); ok {
		st.HasScrub = true
		st.LastScrub = int64(prev)
		st.NotifiedScrub = int64(prev)
		st.HasNotifiedScrub = true
		migrated = append(migrated, legacyScrubCountKey)
	}
	return st, migrated
}

func saveBlockIntegrityState(sink AlarmSink, st blockIntegrityState, migrated []string) {
	if b, err := json.Marshal(st); err == nil {
		sink.SetJSON(blockIntegrityStateKey, string(b))
		for _, k := range migrated {
			sink.DeleteKey(k)
		}
	}
}

func loadBlockErrorsRefState(sink AlarmSink) (blockErrorsRefState, []string) {
	var st blockErrorsRefState
	if raw, ok := sink.GetJSON(blockErrorsRefStateKey); ok {
		if err := json.Unmarshal([]byte(raw), &st); err == nil {
			return st, nil
		}
	}
	var migrated []string
	if prev, ok := sink.GetCounter(legacyBlockErrRefCountKey); ok {
		st.HasBaseline = true
		st.LastCount = int(prev)
		st.NotifiedCount = int(prev)
		migrated = append(migrated, legacyBlockErrRefCountKey)
	}
	return st, migrated
}

func saveBlockErrorsRefState(sink AlarmSink, st blockErrorsRefState, migrated []string) {
	if b, err := json.Marshal(st); err == nil {
		sink.SetJSON(blockErrorsRefStateKey, string(b))
		for _, k := range migrated {
			sink.DeleteKey(k)
		}
	}
}

// Use max instead of sum because a single corrupt block during scrub increments both counters together.
func maxIntegrityDelta(corr float64, scrub int64) int64 {
	c := int64(math.Round(corr))
	if c > scrub {
		return c
	}
	return scrub
}

func formatBlockIntegrityMessage(st blockIntegrityState, level, header string, includeTotals bool) string {
	var parts []string
	if st.PendingCorrDelta > 0 {
		var detail string
		if st.PendingCorrRestart {
			if math.Round(st.PendingCorrDelta) == math.Round(st.LastCorr) {
				detail = fmt.Sprintf("0->%.0f after restart", st.LastCorr)
			} else {
				detail = fmt.Sprintf("current=%.0f, after restart", st.LastCorr)
			}
		} else if st.HasNotifiedCorr && math.Round(st.LastCorr-st.NotifiedCorr) == math.Round(st.PendingCorrDelta) {
			detail = fmt.Sprintf("%.0f->%.0f", st.NotifiedCorr, st.LastCorr)
		} else {
			detail = fmt.Sprintf("current=%.0f", st.LastCorr)
		}
		if includeTotals && st.TotalCorrDelta > st.PendingCorrDelta {
			detail += fmt.Sprintf(", incident total +%.0f", st.TotalCorrDelta)
		}
		parts = append(parts, fmt.Sprintf("corruption=+%.0f (%s)", st.PendingCorrDelta, detail))
	}
	if st.PendingScrubDelta > 0 {
		var detail string
		if st.HasNotifiedScrub && st.LastScrub-st.NotifiedScrub == st.PendingScrubDelta {
			detail = fmt.Sprintf("%d->%d", st.NotifiedScrub, st.LastScrub)
		} else {
			detail = fmt.Sprintf("current=%d", st.LastScrub)
		}
		if includeTotals && st.TotalScrubDelta > st.PendingScrubDelta {
			detail += fmt.Sprintf(", incident total +%d", st.TotalScrubDelta)
		}
		parts = append(parts, fmt.Sprintf("scrub_persistent=+%d (%s)", st.PendingScrubDelta, detail))
	}
	return fmt.Sprintf("[%s] %s: %s", level, header, strings.Join(parts, ", "))
}

func formatBlockIntegrityRecovery(st blockIntegrityState, quietMins int) string {
	var parts []string
	if st.TotalCorrDelta > 0 {
		parts = append(parts, fmt.Sprintf("corruption=+%.0f (current=%.0f)", st.TotalCorrDelta, st.LastCorr))
	}
	if st.TotalScrubDelta > 0 {
		parts = append(parts, fmt.Sprintf("scrub_persistent=+%d (current=%d)", st.TotalScrubDelta, st.LastScrub))
	}
	if len(parts) == 0 {
		return fmt.Sprintf("No new Garage block integrity errors for %dm", quietMins)
	}
	return fmt.Sprintf("No new Garage block integrity errors for %dm (incident total: %s)", quietMins, strings.Join(parts, ", "))
}

func evaluateBlockIntegrityAlarm(
	data *GarageHealthData,
	cfg GarageConfig,
	enabled bool,
	now time.Time,
	sink AlarmSink,
	localDown, localUp func(service, msg string, noInterval bool),
) bool {
	corrAvail := data.Metrics != nil && data.Metrics.Available
	scrubAvail := data.Workers != nil && data.Workers.Error == "" && data.Workers.Scrub != nil
	if !corrAvail && !scrubAvail {
		st, _ := loadBlockIntegrityState(sink)
		return st.Active
	}

	st, migrated := loadBlockIntegrityState(sink)
	var tickCorrDelta float64
	var tickScrubDelta int64

	if corrAvail {
		current := data.Metrics.BlockCorruptionCounter
		switch {
		case !st.HasCorruption:
			st.HasCorruption = true
			st.LastCorr = current
			st.NotifiedCorr = current
			st.HasNotifiedCorr = true
		case current > st.LastCorr:
			tickCorrDelta = current - st.LastCorr
			st.LastCorr = current
		case current < st.LastCorr:
			st.LastCorr = current
			if current > 0 {
				tickCorrDelta = current
				st.PendingCorrRestart = true
			} else if !st.Active {
				st.NotifiedCorr = 0
				st.HasNotifiedCorr = true
			} else {
				st.PendingCorrRestart = true
			}
		}
	}

	if scrubAvail {
		current := data.Workers.Scrub.PersistentErrors
		switch {
		case !st.HasScrub:
			st.HasScrub = true
			st.LastScrub = current
			st.NotifiedScrub = current
			st.HasNotifiedScrub = true
		case current > st.LastScrub:
			tickScrubDelta = current - st.LastScrub
			st.LastScrub = current
		case current < st.LastScrub:
			// Scrub persistentErrors drops when repaired or a new cycle resets it; do not alarm on decrease.
			st.LastScrub = current
			if !st.Active {
				st.NotifiedScrub = current
				st.HasNotifiedScrub = true
			}
		}
	}

	hasTickIncrease := tickCorrDelta > 0 || tickScrubDelta > 0
	if !enabled || !sink.DeliveryEnabled() {
		st.Active = false
		st.IncidentStart = time.Time{}
		st.LastIncAt = time.Time{}
		st.LastNotifiedAt = time.Time{}
		st.EscalatedCritical = false
		st.TotalCorrDelta = 0
		st.TotalScrubDelta = 0
		st.PendingCorrDelta = 0
		st.PendingScrubDelta = 0
		st.PendingCorrRestart = false
		if st.HasCorruption {
			st.NotifiedCorr = st.LastCorr
			st.HasNotifiedCorr = true
		}
		if st.HasScrub {
			st.NotifiedScrub = st.LastScrub
			st.HasNotifiedScrub = true
		}
		saveBlockIntegrityState(sink, st, migrated)
		return hasTickIncrease
	}

	if hasTickIncrease {
		if !st.Active {
			st.Active = true
			st.IncidentStart = now
		}
		st.LastIncAt = now
		st.TotalCorrDelta += tickCorrDelta
		st.TotalScrubDelta += tickScrubDelta
		st.PendingCorrDelta += tickCorrDelta
		st.PendingScrubDelta += tickScrubDelta
	}

	if !st.Active {
		saveBlockIntegrityState(sink, st, migrated)
		return false
	}

	digestMins := counterDigestMinutes(cfg)
	quietMins := counterQuietRecoveryMinutes(cfg)
	burstCrit := counterBurstCrit(cfg)
	digestInterval := time.Duration(digestMins) * time.Minute
	quietInterval := time.Duration(quietMins) * time.Minute

	hasPending := st.PendingCorrDelta > 0 || st.PendingScrubDelta > 0
	incidentDelta := maxIntegrityDelta(st.TotalCorrDelta, st.TotalScrubDelta)
	pendingDelta := maxIntegrityDelta(st.PendingCorrDelta, st.PendingScrubDelta)

	commitDelivered := func(escalated bool) {
		st.LastNotifiedAt = now
		if escalated {
			st.EscalatedCritical = true
		}
		st.PendingCorrDelta = 0
		st.PendingScrubDelta = 0
		st.PendingCorrRestart = false
		if st.HasCorruption {
			st.NotifiedCorr = st.LastCorr
			st.HasNotifiedCorr = true
		}
		if st.HasScrub {
			st.NotifiedScrub = st.LastScrub
			st.HasNotifiedScrub = true
		}
	}

	switch {
	case st.LastNotifiedAt.IsZero() && hasPending:
		isCrit := incidentDelta >= burstCrit || pendingDelta >= burstCrit
		level := "WARNING"
		header := "Garage block integrity errors increased"
		if isCrit {
			level = "CRITICAL"
			header = "Garage block integrity burst detected"
		}
		localDown(blockIntegrityService, formatBlockIntegrityMessage(st, level, header, false), true)
		if sink.AlarmLocked(blockIntegrityService) {
			commitDelivered(isCrit)
		}
	case !st.LastNotifiedAt.IsZero() && !st.EscalatedCritical && incidentDelta >= burstCrit && hasPending:
		localDown(blockIntegrityService, formatBlockIntegrityMessage(st, "CRITICAL", "Garage block integrity burst threshold reached", true), true)
		if sink.AlarmLocked(blockIntegrityService) {
			commitDelivered(true)
		}
	case !st.LastNotifiedAt.IsZero() && hasPending && now.Sub(st.LastNotifiedAt) >= digestInterval:
		level := "WARNING"
		if st.EscalatedCritical {
			level = "CRITICAL"
		}
		header := fmt.Sprintf("Garage block integrity digest (%dm)", digestMins)
		localDown(blockIntegrityService, formatBlockIntegrityMessage(st, level, header, true), true)
		if sink.AlarmLocked(blockIntegrityService) {
			commitDelivered(st.EscalatedCritical)
		}
	case !st.LastNotifiedAt.IsZero() && now.Sub(st.LastIncAt) >= quietInterval:
		localUp(blockIntegrityService, formatBlockIntegrityRecovery(st, quietMins), true)
		if !sink.AlarmLocked(blockIntegrityService) {
			st.Active = false
			st.IncidentStart = time.Time{}
			st.LastIncAt = time.Time{}
			st.LastNotifiedAt = time.Time{}
			st.EscalatedCritical = false
			st.TotalCorrDelta = 0
			st.TotalScrubDelta = 0
			st.PendingCorrDelta = 0
			st.PendingScrubDelta = 0
			st.PendingCorrRestart = false
			if st.HasCorruption {
				st.NotifiedCorr = st.LastCorr
				st.HasNotifiedCorr = true
			}
			if st.HasScrub {
				st.NotifiedScrub = st.LastScrub
				st.HasNotifiedScrub = true
			}
			saveBlockIntegrityState(sink, st, migrated)
			return false
		}
	}

	saveBlockIntegrityState(sink, st, migrated)
	return true
}

func evaluateBlockErrorsRefAlarm(
	data *GarageHealthData,
	cfg GarageConfig,
	enabled bool,
	now time.Time,
	sink AlarmSink,
	localDown, localUp func(service, msg string, noInterval bool),
) bool {
	if data.BlockErrors == nil || data.BlockErrors.Error != "" {
		st, _ := loadBlockErrorsRefState(sink)
		return st.Active
	}

	st, migrated := loadBlockErrorsRefState(sink)
	current := data.BlockErrors.Referenced
	tickDelta := 0

	switch {
	case !st.HasBaseline:
		st.HasBaseline = true
		st.LastCount = current
		st.NotifiedCount = current
	case current > st.LastCount:
		tickDelta = current - st.LastCount
		st.LastCount = current
	case current < st.LastCount:
		st.LastCount = current
		if !st.Active {
			st.NotifiedCount = current
		}
	}

	if !enabled || !sink.DeliveryEnabled() {
		st.Active = false
		st.IncidentStart = time.Time{}
		st.LastIncAt = time.Time{}
		st.LastNotifiedAt = time.Time{}
		st.TotalDelta = 0
		st.PendingDelta = 0
		st.NotifiedCount = st.LastCount
		saveBlockErrorsRefState(sink, st, migrated)
		return tickDelta > 0
	}

	if tickDelta > 0 {
		if !st.Active {
			st.Active = true
			st.IncidentStart = now
		}
		st.LastIncAt = now
		st.TotalDelta += tickDelta
		st.PendingDelta += tickDelta
	}

	if !st.Active {
		// Clear a pre-upgrade alarm lock when no new incident is active.
		if sink.AlarmLocked(blockErrorsRefService) {
			localUp(blockErrorsRefService, fmt.Sprintf("No new Garage referenced block errors (current=%d)", st.LastCount), true)
		}
		saveBlockErrorsRefState(sink, st, migrated)
		return false
	}

	digestMins := counterDigestMinutes(cfg)
	quietMins := counterQuietRecoveryMinutes(cfg)
	digestInterval := time.Duration(digestMins) * time.Minute
	quietInterval := time.Duration(quietMins) * time.Minute

	switch {
	case st.LastNotifiedAt.IsZero() && st.PendingDelta > 0:
		msg := fmt.Sprintf("[CRITICAL] Garage referenced block errors increased by +%d (prev=%d, current=%d)", st.PendingDelta, st.NotifiedCount, st.LastCount)
		if st.LastCount-st.NotifiedCount != st.PendingDelta {
			msg = fmt.Sprintf("[CRITICAL] Garage referenced block errors increased by +%d (current=%d)", st.PendingDelta, st.LastCount)
		}
		localDown(blockErrorsRefService, msg, true)
		if sink.AlarmLocked(blockErrorsRefService) {
			st.LastNotifiedAt = now
			st.NotifiedCount = st.LastCount
			st.PendingDelta = 0
		}
	case !st.LastNotifiedAt.IsZero() && st.PendingDelta > 0 && now.Sub(st.LastNotifiedAt) >= digestInterval:
		msg := fmt.Sprintf("[CRITICAL] Garage referenced block errors digest (%dm): +%d (prev=%d, current=%d, incident total +%d)", digestMins, st.PendingDelta, st.NotifiedCount, st.LastCount, st.TotalDelta)
		if st.LastCount-st.NotifiedCount != st.PendingDelta {
			msg = fmt.Sprintf("[CRITICAL] Garage referenced block errors digest (%dm): +%d (current=%d, incident total +%d)", digestMins, st.PendingDelta, st.LastCount, st.TotalDelta)
		}
		localDown(blockErrorsRefService, msg, true)
		if sink.AlarmLocked(blockErrorsRefService) {
			st.LastNotifiedAt = now
			st.NotifiedCount = st.LastCount
			st.PendingDelta = 0
		}
	case !st.LastNotifiedAt.IsZero() && now.Sub(st.LastIncAt) >= quietInterval:
		msg := fmt.Sprintf("No new Garage referenced block errors for %dm (incident total +%d, current=%d)", quietMins, st.TotalDelta, st.LastCount)
		localUp(blockErrorsRefService, msg, true)
		if !sink.AlarmLocked(blockErrorsRefService) {
			st.Active = false
			st.IncidentStart = time.Time{}
			st.LastIncAt = time.Time{}
			st.LastNotifiedAt = time.Time{}
			st.TotalDelta = 0
			st.PendingDelta = 0
			st.NotifiedCount = st.LastCount
			saveBlockErrorsRefState(sink, st, migrated)
			return false
		}
	}

	saveBlockErrorsRefState(sink, st, migrated)
	return true
}

func evaluateMediumTierAlarms(
	data *GarageHealthData,
	cfg GarageConfig,
	enabled bool,
	now time.Time,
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

	if evaluateBlockErrorsRefAlarm(data, cfg, enabled, now, sink, localDown, localUp) {
		hasUnhealthy = true
	}

	if evaluateBlockIntegrityAlarm(data, cfg, enabled, now, sink, localDown, localUp) {
		hasUnhealthy = true
	}

	if !data.IsLeader {
		// Only clear cluster alarm state when leadership was actually resolved, not on a transient GetClusterStatus error.
		canClearCluster := cfg.Garage.ClusterRole == "local" ||
			(data.Cluster != nil && data.Cluster.Error == "" && len(data.Cluster.Nodes) > 0)
		if canClearCluster {
			for _, key := range clusterAlarmKeys {
				sink.ClearAlarmState(key)
			}
			sink.DeleteKey(clusterHealthLevelKey)
		}
		return hasUnhealthy
	}

	// Skip cluster health evaluation when GetClusterHealth failed because garage_admin_api already covers it.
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

		var downNodes []string
		for _, n := range data.Cluster.Nodes {
			if !n.IsUp {
				label := n.Hostname
				if label == "" {
					label = shortNodeID(n.ID)
				}
				isStorage := n.IsStorage || (n.Role != nil && n.Role.Capacity != nil && *n.Role.Capacity > 0)
				if isStorage {
					critical = true
				} else if n.Role != nil {
					label += " [gateway]"
				} else {
					label += " [no-role]"
				}
				if n.LastSeenSecsAgo != nil {
					downNodes = append(downNodes, fmt.Sprintf("%s (last seen %ds ago)", label, *n.LastSeenSecsAgo))
				} else {
					downNodes = append(downNodes, label)
				}
			}
		}
		if len(downNodes) > 0 {
			problems = append(problems, "downNodes=["+strings.Join(downNodes, ", ")+"]")
		}

		if len(problems) > 0 {
			hasUnhealthy = true
			level := "WARNING"
			if critical {
				level = "CRITICAL"
			}
			msg := fmt.Sprintf("[%s] Garage cluster unhealthy: %s", level, strings.Join(problems, ", "))
			prevLevel, _ := sink.GetJSON(clusterHealthLevelKey)
			// Bypass lock once when escalating a locked WARNING to CRITICAL so storage loss is never swallowed.
			escalating := enabled && sink.AlarmLocked("garage_cluster_health") && prevLevel == "WARNING" && level == "CRITICAL"
			clusterDown("garage_cluster_health", msg, escalating)
			if enabled && sink.AlarmLocked("garage_cluster_health") {
				if prevLevel == "" || (prevLevel == "WARNING" && level == "CRITICAL") {
					sink.SetJSON(clusterHealthLevelKey, level)
				}
			}
		} else {
			clusterUp("garage_cluster_health", fmt.Sprintf("Garage cluster healthy (%d/%d storage nodes up, %d/%d partitions ok)", ch.StorageNodesUp, ch.StorageNodes, ch.PartitionsAllOk, ch.Partitions), false)
			if !sink.AlarmLocked("garage_cluster_health") {
				sink.DeleteKey(clusterHealthLevelKey)
			}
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

	limit := strconv.FormatFloat(cfg.Garage.Thresholds.BucketSizeWarnPct, 'f', 0, 64)
	hasUnhealthy := false
	var exceeded []BucketSummary
	var issueLinks []string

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
				bLimit := limit
				if !b.SizeExceeded && b.ObjectsExceeded {
					bLimit = strconv.FormatFloat(cfg.Garage.Thresholds.BucketObjectsWarnPct, 'f', 0, 64)
				}
				_, tableOnly := createExceededBucketTable([]BucketSummary{*b}, cfg)
				pct := bucketReportPercent(*b)
				subject := clusterID + " için " + b.Name + " Garage bucket doluluk seviyesi %" + bLimit + " üstüne çıktı"
				updateMsg := tableOnly
				if deltaStr, ok := formatBucketPercentDelta(sink, svc, b.Name, pct); ok {
					updateMsg = deltaStr + "\n" + tableOnly
				}
				sink.IssueCheckDownOnIncrease(svc, subject, tableOnly, updateMsg, b.Name, pct)
				if id := sink.IssueShow(svc); id != "" {
					issueLinks = append(issueLinks, "Redmine Issue ("+b.Name+"): "+sink.RedmineDisplayURL()+"/issues/"+id)
				}
			}
		}

		if multipartThreshold > 0 && b.UnfinishedMultipartBytes >= multipartThreshold {
			b.MultipartExceeded = true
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
				sink.IssueClearPercentTracking(svc)
			case b.Ignored:
				sink.IssueCheckUp(svc, clusterID+" için "+b.Name+" Garage bucket'ı hariç tutulduğu için kapatılıyor.")
				sink.IssueClearPercentTracking(svc)
			case !b.SizeExceeded && !b.ObjectsExceeded:
				sink.IssueCheckUp(svc, clusterID+" için "+b.Name+" Garage bucket doluluk seviyesi %"+limit+" altına indi, kapatılıyor.")
				sink.IssueClearPercentTracking(svc)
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
		clusterUp("garage_buckets", "All Garage buckets are below "+limit+"% usage.", false)
	}

	return hasUnhealthy
}

func bucketReportPercent(b BucketSummary) float64 {
	if !b.SizeExceeded && b.ObjectsExceeded {
		return b.ObjectsPct
	}
	return b.SizePct
}

func formatBucketPercentDelta(sink AlarmSink, service, bucketName string, currentPct float64) (string, bool) {
	previousPct, found := sink.IssueLastReportedPercent(service, bucketName)
	if !found || math.Round(currentPct) <= math.Round(previousPct) {
		return "", false
	}
	line := "**" + bucketName + " bucket'ı için doluluk yükseldi: %" +
		strconv.FormatFloat(previousPct, 'f', 0, 64) + " → %" +
		strconv.FormatFloat(currentPct, 'f', 0, 64) + "**"
	return line, true
}

func createExceededBucketTable(exceeded []BucketSummary, cfg GarageConfig) (string, string) {
	var rows [][]string
	for _, b := range exceeded {
		pct := b.SizePct
		used := common.ConvertBytes(b.Bytes)
		total := "-"
		if !b.SizeExceeded && b.ObjectsExceeded && b.MaxObjects != nil && *b.MaxObjects > 0 {
			pct = b.ObjectsPct
			used = strconv.FormatUint(b.Objects, 10) + " objs"
			total = strconv.FormatUint(*b.MaxObjects, 10) + " objs"
		} else if b.MaxSize != nil && *b.MaxSize > 0 {
			total = common.ConvertBytes(*b.MaxSize)
		}
		rows = append(rows, []string{
			strconv.FormatFloat(math.Floor(pct), 'f', 0, 64),
			used,
			total,
			b.Name,
		})
	}
	tableOnly := renderMarkdownTable([]string{"%", "Used", "Total", "Bucket"}, rows)
	limit := strconv.FormatFloat(cfg.Garage.Thresholds.BucketSizeWarnPct, 'f', 0, 64)
	fullMsg := "Garage bucket usage level has exceeded " + limit + "% for the following buckets;\n\n" + tableOnly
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
