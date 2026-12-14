//go:build linux

package garageHealth

import (
	"context"
	"net/http"
	"os"
	"sort"
	"strings"
	"time"

	"github.com/monobilisim/monokit/common"
	"github.com/rs/zerolog/log"
)

const pluginVersion = "1.0.0"

type collectorDeps struct {
	serviceActive func(unit string) bool
	diskProbe     diskProber
	readLMDB      func(metadataDir string) (*LMDBStats, error)
	countRPC      func(port int, warn int) RPCConnStatus
	alarmSink     AlarmSink
	cache         CacheStore
	now           func() time.Time
}

func defaultCollectorDeps() collectorDeps {
	return collectorDeps{
		serviceActive: common.SystemdUnitActive,
		diskProbe:     defaultDiskProbe,
		readLMDB:      ReadLMDBStats,
		countRPC:      CountRPCEstablished,
		alarmSink:     defaultAlarmSink{},
		cache:         healthDBCacheStore{},
		now:           time.Now,
	}
}

func CollectGarageHealthData(cfg GarageConfig, hostname string) *GarageHealthData {
	return collectGarageHealthDataWithDeps(cfg, hostname, defaultCollectorDeps())
}

func collectGarageHealthDataWithDeps(cfg GarageConfig, hostname string, deps collectorDeps) *GarageHealthData {
	nowFn := deps.now
	if nowFn == nil {
		nowFn = time.Now
	}
	now := nowFn()

	if hostname == "" {
		hostname, _ = os.Hostname()
	}

	data := &GarageHealthData{
		Version:     pluginVersion,
		LastChecked: now.Format("2006-01-02 15:04:05"),
		checkedAt:   now,
		Hostname:    hostname,
		ClusterName: cfg.Garage.ClusterName,
		ClusterRole: cfg.Garage.ClusterRole,
		Service: ServiceStatus{
			Name:   cfg.Garage.ServiceName,
			Active: deps.serviceActive(cfg.Garage.ServiceName),
		},
	}

	var tomlCfg *GarageTomlConfig
	if tomlPath, err := DiscoverTomlPath(cfg.Garage.ConfigPath); err == nil {
		if parsed, parseErr := ParseGarageToml(tomlPath); parseErr == nil {
			tomlCfg = parsed
			data.ConfigPath = parsed.ConfigPath
			data.DBEngine = parsed.DBEngine
		} else {
			log.Warn().Err(parseErr).Str("component", "garageHealth").Str("path", tomlPath).Msg("Failed to parse garage config.toml")
		}
	} else {
		log.Debug().Err(err).Str("component", "garageHealth").Msg("Garage config.toml not found")
	}

	adminURL := defaultAdminURL
	adminToken := ""
	metricsToken := ""
	rpcPort := defaultRPCPort
	var metadataDir string
	var dataDirs []string

	if tomlCfg != nil {
		adminURL = tomlCfg.AdminURL
		adminToken = tomlCfg.AdminToken
		metricsToken = tomlCfg.MetricsToken
		rpcPort = tomlCfg.RPCPort
		metadataDir = tomlCfg.MetadataDir
		dataDirs = tomlCfg.DataDirs
	}
	if cfg.Garage.AdminURL != "" {
		adminURL = bindAddrToURL(cfg.Garage.AdminURL, defaultAdminURL)
	}
	if cfg.Garage.AdminToken != "" {
		adminToken = cfg.Garage.AdminToken
	} else if adminToken == "" {
		adminToken = os.Getenv("GARAGE_ADMIN_TOKEN")
	}
	if cfg.Garage.MetricsToken != "" {
		metricsToken = cfg.Garage.MetricsToken
	} else if metricsToken == "" {
		metricsToken = os.Getenv("GARAGE_METRICS_TOKEN")
	}
	data.AdminURL = adminURL

	// Fast tier local checks always run regardless of API availability.
	if metadataDir != "" || len(dataDirs) > 0 {
		data.Disks = checkDisksWithProber(metadataDir, dataDirs, cfg, deps.diskProbe)
	}
	if data.DBEngine == "lmdb" && metadataDir != "" {
		lmdbStats, err := deps.readLMDB(metadataDir)
		if err != nil {
			log.Error().Err(err).Str("component", "garageHealth").Msg("Failed to read LMDB stats")
		}
		data.LMDB = lmdbStats
	}
	data.RPCConn = deps.countRPC(rpcPort, cfg.Garage.Thresholds.RPCConnWarn)

	timeout := time.Duration(cfg.Garage.TimeoutSeconds) * time.Second
	client := NewAdminClient(adminURL, adminToken, metricsToken, timeout)
	ctx := context.Background()

	statusCode, latency, err := client.CheckHealth(ctx)
	data.HealthAPI.StatusCode = statusCode
	data.HealthAPI.LatencyMs = float64(latency.Microseconds()) / 1000.0
	if err != nil {
		data.HealthAPI.Reachable = false
		data.HealthAPI.Status = "critical"
		data.HealthAPI.Error = err.Error()
	} else {
		data.HealthAPI.Reachable = true
		switch {
		case statusCode != http.StatusOK:
			data.HealthAPI.Status = "critical"
		case data.HealthAPI.LatencyMs >= float64(cfg.Garage.Thresholds.HealthCritMs):
			data.HealthAPI.Status = "critical"
		case data.HealthAPI.LatencyMs >= float64(cfg.Garage.Thresholds.HealthWarnMs):
			data.HealthAPI.Status = "warning"
		default:
			data.HealthAPI.Status = "ok"
		}
	}

	scope := alarmEvalScope{}
	backpressure := !data.HealthAPI.Reachable ||
		data.HealthAPI.StatusCode != http.StatusOK ||
		data.HealthAPI.LatencyMs >= float64(cfg.Garage.Thresholds.HealthCritMs)

	apiInterval := apiCheckInterval(cfg)
	bucketInterval := bucketCheckInterval(cfg)
	apiSucceeded := false

	if backpressure {
		// Skip heavy Admin API calls while Garage is already degraded or under LMDB/tokio pressure.
		data.APIBackpressure = true
		if cachedUnhealthy, ok := applyCachedAPI(deps.cache, cfg, data, now, true); ok {
			scope.cachedAPIUnhealthy = cachedUnhealthy
		}
		if data.IsLeader {
			if cachedUnhealthy, ok := applyCachedBuckets(deps.cache, data, now, true); ok {
				scope.cachedBucketsUnhealthy = cachedUnhealthy
			}
		}
	} else {
		if apiInterval > 0 {
			if cachedUnhealthy, ok := applyCachedAPI(deps.cache, cfg, data, now, false); ok {
				scope.apiFresh = false
				scope.cachedAPIUnhealthy = cachedUnhealthy
			} else {
				apiSucceeded = collectMediumTierAPI(ctx, client, cfg, metricsToken, data)
				scope.apiFresh = true
			}
		} else {
			apiSucceeded = collectMediumTierAPI(ctx, client, cfg, metricsToken, data)
			scope.apiFresh = true
		}

		if data.IsLeader {
			if bucketInterval > 0 {
				if cachedUnhealthy, ok := applyCachedBuckets(deps.cache, data, now, false); ok {
					scope.bucketsFresh = false
					scope.cachedBucketsUnhealthy = cachedUnhealthy
				} else if collectSlowTierBuckets(ctx, client, cfg, data) {
					scope.bucketsFresh = true
				}
			} else if collectSlowTierBuckets(ctx, client, cfg, data) {
				scope.bucketsFresh = true
			}
		}
	}

	evalRes := evaluateAlarmsWithScope(data, cfg, deps.alarmSink, scope)

	if scope.apiFresh && apiSucceeded {
		saveCachedJSON(deps.cache, cacheKeyAPI, apiCachePayload{
			NodeID:        data.NodeID,
			GarageVersion: data.GarageVersion,
			DBEngine:      data.DBEngine,
			IsLeader:      data.IsLeader,
			IsStandalone:  data.IsStandalone,
			LeaderNodeID:  data.LeaderNodeID,
			Unhealthy:     evalRes.apiUnhealthy,
			Cluster:       data.Cluster,
			BlockErrors:   data.BlockErrors,
			Workers:       data.Workers,
			NodeStats:     data.NodeStats,
			Metrics:       data.Metrics,
		}, now, apiInterval)
	}
	if scope.bucketsFresh && data.IsLeader {
		saveCachedJSON(deps.cache, cacheKeyBuckets, bucketsCachePayload{
			Buckets:   data.Buckets,
			Unhealthy: evalRes.bucketsUnhealthy,
		}, now, bucketInterval)
	}

	return data
}

func applyCachedAPI(store CacheStore, cfg GarageConfig, data *GarageHealthData, now time.Time, ignoreExpiry bool) (bool, bool) {
	cached, cachedAt, ok := loadCachedJSON[apiCachePayload](store, cacheKeyAPI, now, ignoreExpiry)
	if !ok {
		return false, false
	}
	data.NodeID = cached.NodeID
	data.GarageVersion = cached.GarageVersion
	if data.DBEngine == "" {
		data.DBEngine = cached.DBEngine
	}
	data.IsLeader = cached.IsLeader
	data.IsStandalone = cached.IsStandalone
	data.LeaderNodeID = cached.LeaderNodeID
	switch cfg.Garage.ClusterRole {
	case "local":
		data.IsLeader = false
		data.LeaderNodeID = ""
	case "leader":
		data.IsLeader = true
		data.LeaderNodeID = data.NodeID
	}
	if data.ClusterName == "" {
		_, data.ClusterName = resolveClusterAlarmTarget(cfg, data)
	}
	data.Cluster = cached.Cluster
	data.BlockErrors = cached.BlockErrors
	data.Workers = cached.Workers
	data.NodeStats = cached.NodeStats
	data.Metrics = cached.Metrics
	data.APICached = true
	data.APICachedAt = &cachedAt
	return cached.Unhealthy, true
}

func applyCachedBuckets(store CacheStore, data *GarageHealthData, now time.Time, ignoreExpiry bool) (bool, bool) {
	cached, cachedAt, ok := loadCachedJSON[bucketsCachePayload](store, cacheKeyBuckets, now, ignoreExpiry)
	if !ok {
		return false, false
	}
	data.Buckets = cached.Buckets
	data.BucketsCached = true
	data.BucketsCachedAt = &cachedAt
	return cached.Unhealthy, true
}

func collectMediumTierAPI(ctx context.Context, client *AdminClient, cfg GarageConfig, metricsToken string, data *GarageHealthData) bool {
	nodeInfoOK := false
	statusOK := false
	healthOK := false
	var coreErrors []string

	if nodeInfo, err := client.GetNodeInfo(ctx); err == nil {
		nodeInfoOK = true
		data.NodeID = nodeInfo.NodeID
		data.GarageVersion = nodeInfo.GarageVersion
		if data.DBEngine == "" && nodeInfo.DBEngine != "" {
			data.DBEngine = strings.ToLower(nodeInfo.DBEngine)
		}
	} else {
		log.Error().Err(err).Str("component", "garageHealth").Msg("GetNodeInfo failed")
		coreErrors = append(coreErrors, "GetNodeInfo: "+err.Error())
	}

	if blockErrs, err := client.ListBlockErrors(ctx); err == nil {
		summary := &BlockErrorSummary{Total: len(blockErrs)}
		for _, be := range blockErrs {
			if be.Refcount > 0 {
				summary.Referenced++
			} else {
				summary.Unreferenced++
			}
		}
		data.BlockErrors = summary
	} else {
		data.BlockErrors = &BlockErrorSummary{Error: err.Error()}
	}

	if nodeStats, err := client.GetNodeStatistics(ctx); err == nil {
		summary := &NodeStatsSummary{}
		if nodeStats.BlockManagerStats != nil {
			summary.RCEntries = nodeStats.BlockManagerStats.RCEntries
			summary.ResyncQueueLen = nodeStats.BlockManagerStats.ResyncQueueLen
			summary.ResyncErrors = nodeStats.BlockManagerStats.ResyncErrors
		}
		for _, ts := range nodeStats.TableStats {
			summary.MerkleQueueLen += ts.MerkleQueueLen
			summary.InsertQueueLen += ts.InsertQueueLen
			summary.GCQueueLen += ts.GCQueueLen
		}
		data.NodeStats = summary
	} else {
		data.NodeStats = &NodeStatsSummary{Error: err.Error()}
	}

	if workers, err := client.ListWorkers(ctx); err == nil {
		ws := &WorkerSummary{Total: len(workers)}
		for _, w := range workers {
			if w.State.Name == "busy" {
				ws.Busy++
			}
			var persistent int64
			if w.PersistentErrors != nil {
				persistent = *w.PersistentErrors
			}
			if w.ConsecutiveErrors > 0 {
				ew := WorkerErrorInfo{
					Name:              w.Name,
					State:             w.State.Name,
					ConsecutiveErrors: w.ConsecutiveErrors,
					PersistentErrors:  persistent,
				}
				if w.LastError != nil {
					ew.LastError = w.LastError.Message
				}
				ws.ErrorWorkers = append(ws.ErrorWorkers, ew)
			}
			if strings.Contains(strings.ToLower(w.Name), "scrub") {
				si := &ScrubWorkerInfo{
					State:            w.State.Name,
					PersistentErrors: persistent,
				}
				if w.Progress != nil {
					si.Progress = *w.Progress
				}
				ws.Scrub = si
			}
		}
		data.Workers = ws
	} else {
		data.Workers = &WorkerSummary{Error: err.Error()}
	}

	if metricsToken != "" {
		metrics, mErr := client.FetchMetrics(ctx)
		if mErr != nil {
			log.Debug().Err(mErr).Str("component", "garageHealth").Msg("Optional /metrics fetch failed")
		}
		data.Metrics = metrics
	}

	cluster := &ClusterStatus{}
	data.Cluster = cluster

	var rawNodes []NodeResp
	if statusResp, err := client.GetClusterStatus(ctx); err == nil {
		statusOK = true
		cluster.LayoutVersion = statusResp.LayoutVersion
		rawNodes = statusResp.Nodes
		versionSet := make(map[string]struct{})
		for _, n := range statusResp.Nodes {
			var roleSummary *NodeRoleSummary
			if n.Role != nil {
				var capCopy *uint64
				if n.Role.Capacity != nil {
					v := *n.Role.Capacity
					capCopy = &v
				}
				roleSummary = &NodeRoleSummary{
					Zone:     n.Role.Zone,
					Capacity: capCopy,
					Tags:     append([]string(nil), n.Role.Tags...),
				}
			}
			ns := NodeSummary{
				ID:              n.ID,
				Hostname:        n.Hostname,
				GarageVersion:   n.GarageVersion,
				IsUp:            n.IsUp,
				Draining:        n.Draining,
				Role:            roleSummary,
				IsStorage:       n.isStorageNode(),
				LastSeenSecsAgo: n.LastSeenSecsAgo,
				ResyncQueueLen:  n.ResyncQueueLen,
			}
			if n.DataPartition != nil && n.DataPartition.Total > 0 {
				var used uint64
				if n.DataPartition.Total >= n.DataPartition.Available {
					used = n.DataPartition.Total - n.DataPartition.Available
				}
				pct := float64(used) * 100 / float64(n.DataPartition.Total)
				ns.DataUsedPct = &pct
			}
			if n.MetadataPartition != nil && n.MetadataPartition.Total > 0 {
				var used uint64
				if n.MetadataPartition.Total >= n.MetadataPartition.Available {
					used = n.MetadataPartition.Total - n.MetadataPartition.Available
				}
				pct := float64(used) * 100 / float64(n.MetadataPartition.Total)
				ns.MetaUsedPct = &pct
			}
			cluster.Nodes = append(cluster.Nodes, ns)
			if n.IsUp && n.GarageVersion != "" {
				versionSet[n.GarageVersion] = struct{}{}
			}
		}
		for v := range versionSet {
			cluster.Versions = append(cluster.Versions, v)
		}
		sort.Strings(cluster.Versions)
		cluster.VersionMismatch = len(cluster.Versions) > 1
	} else {
		cluster.Error = err.Error()
		coreErrors = append(coreErrors, "GetClusterStatus: "+err.Error())
	}

	if healthResp, err := client.GetClusterHealth(ctx); err == nil {
		healthOK = true
		cluster.Health = &ClusterHealthSummary{
			Status:           healthResp.Status,
			KnownNodes:       healthResp.KnownNodes,
			ConnectedNodes:   healthResp.ConnectedNodes,
			StorageNodes:     healthResp.StorageNodes,
			StorageNodesUp:   healthResp.StorageNodesUp,
			Partitions:       healthResp.Partitions,
			PartitionsQuorum: healthResp.PartitionsQuorum,
			PartitionsAllOk:  healthResp.PartitionsAllOk,
		}
	} else {
		coreErrors = append(coreErrors, "GetClusterHealth: "+err.Error())
	}

	if len(coreErrors) > 0 {
		data.AdminAPIError = strings.Join(coreErrors, "; ")
	}

	data.IsLeader, data.IsStandalone, data.LeaderNodeID = electLeader(cfg.Garage.ClusterRole, data.NodeID, rawNodes)
	if data.ClusterName == "" {
		_, data.ClusterName = resolveClusterAlarmTarget(cfg, data)
	}

	// Layout endpoints only run on the leader to keep cluster-wide traffic minimal.
	if data.IsLeader {
		if layoutResp, err := client.GetClusterLayout(ctx); err == nil {
			cluster.LayoutVersion = layoutResp.Version
			cluster.StagedChanges = len(layoutResp.StagedRoleChanges)
		}

		if histResp, err := client.GetClusterLayoutHistory(ctx); err == nil {
			cluster.LayoutVersion = histResp.CurrentVersion
			cluster.MinAck = histResp.MinAck
			draining := 0
			for _, v := range histResp.Versions {
				if strings.EqualFold(v.Status, "Draining") {
					draining++
				}
			}
			cluster.DrainingVersions = draining
		}
	}

	return nodeInfoOK && statusOK && healthOK
}

func collectSlowTierBuckets(ctx context.Context, client *AdminClient, cfg GarageConfig, data *GarageHealthData) bool {
	bucketsResp, err := client.ListBucketsInfo(ctx)
	if err != nil {
		log.Error().Err(err).Str("component", "garageHealth").Msg("ListBucketsInfo failed")
		return false
	}

	ignoreSet := make(map[string]bool, len(cfg.Garage.BucketIgnore))
	for _, ig := range cfg.Garage.BucketIgnore {
		ignoreSet[strings.TrimSpace(ig)] = true
	}

	buckets := make([]BucketSummary, 0, len(bucketsResp))
	for _, b := range bucketsResp {
		aliases := append([]string(nil), b.GlobalAliases...)
		sort.Strings(aliases)
		name := b.ID
		if len(aliases) > 0 {
			name = aliases[0]
		}

		ignored := ignoreSet[b.ID] || ignoreSet[name]
		if !ignored {
			for _, a := range aliases {
				if ignoreSet[a] {
					ignored = true
					break
				}
			}
		}

		bs := BucketSummary{
			ID:                         b.ID,
			Name:                       name,
			Aliases:                    aliases,
			Objects:                    b.Objects,
			Bytes:                      b.Bytes,
			MaxSize:                    b.Quotas.MaxSize,
			MaxObjects:                 b.Quotas.MaxObjects,
			UnfinishedUploads:          b.UnfinishedUploads,
			UnfinishedMultipartUploads: b.UnfinishedMultipartUploads,
			UnfinishedMultipartBytes:   b.UnfinishedMultipartBytes,
			Ignored:                    ignored,
		}
		if b.Quotas.MaxSize != nil && *b.Quotas.MaxSize > 0 {
			bs.SizePct = float64(b.Bytes) * 100 / float64(*b.Quotas.MaxSize)
		}
		if b.Quotas.MaxObjects != nil && *b.Quotas.MaxObjects > 0 {
			bs.ObjectsPct = float64(b.Objects) * 100 / float64(*b.Quotas.MaxObjects)
		}
		buckets = append(buckets, bs)
	}

	sort.Slice(buckets, func(i, j int) bool {
		if buckets[i].SizePct != buckets[j].SizePct {
			return buckets[i].SizePct > buckets[j].SizePct
		}
		return buckets[i].Name < buckets[j].Name
	})

	data.Buckets = buckets
	return true
}
