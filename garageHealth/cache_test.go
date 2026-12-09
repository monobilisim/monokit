//go:build linux

package garageHealth

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"
)

type memCacheEntry struct {
	payload     string
	cachedAt    time.Time
	nextCheckAt *time.Time
}

type memCacheStore struct {
	mu      sync.Mutex
	entries map[string]memCacheEntry
}

func newMemCacheStore() *memCacheStore {
	return &memCacheStore{entries: make(map[string]memCacheEntry)}
}

func (m *memCacheStore) Get(key string) (string, time.Time, *time.Time, bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	e, ok := m.entries[key]
	if !ok {
		return "", time.Time{}, nil, false, nil
	}
	return e.payload, e.cachedAt, e.nextCheckAt, true, nil
}

func (m *memCacheStore) Put(key string, payload string, nextCheckAt *time.Time, cachedAt time.Time) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.entries[key] = memCacheEntry{
		payload:     payload,
		cachedAt:    cachedAt,
		nextCheckAt: nextCheckAt,
	}
	return nil
}

func newMockGarageServer(t *testing.T, selfID string, healthStatus int, healthDelay time.Duration) (*httptest.Server, *map[string]int, *sync.Mutex) {
	t.Helper()
	var mu sync.Mutex
	hits := make(map[string]int)

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		hits[r.URL.Path]++
		mu.Unlock()

		switch r.URL.Path {
		case "/health":
			if healthDelay > 0 {
				time.Sleep(healthDelay)
			}
			w.WriteHeader(healthStatus)
		case "/v2/GetNodeInfo":
			w.Write([]byte(`{"success":{"` + selfID + `":{"nodeId":"` + selfID + `","garageVersion":"v2.6.0","dbEngine":"lmdb","hostname":"host-1"}},"error":{}}`))
		case "/v2/GetClusterHealth":
			w.Write([]byte(`{"status":"healthy","knownNodes":2,"connectedNodes":2,"storageNodes":2,"storageNodesUp":2,"partitions":256,"partitionsQuorum":256,"partitionsAllOk":256}`))
		case "/v2/GetClusterStatus":
			w.Write([]byte(`{"layoutVersion":5,"nodes":[{"id":"node-a","hostname":"host-a","garageVersion":"v2.6.0","isUp":true,"draining":false},{"id":"node-b","hostname":"host-b","garageVersion":"v2.6.0","isUp":true,"draining":false}]}`))
		case "/v2/GetClusterLayout":
			w.Write([]byte(`{"version":5,"stagedRoleChanges":[]}`))
		case "/v2/GetClusterLayoutHistory":
			w.Write([]byte(`{"currentVersion":5,"minAck":5,"versions":[{"version":5,"status":"Current","storageNodes":2,"gatewayNodes":0}]}`))
		case "/v2/ListBucketsInfo":
			w.Write([]byte(`[{"id":"b1","globalAliases":["hot-bucket"],"objects":50,"bytes":950,"quotas":{"maxSize":1000}}]`))
		case "/v2/ListBlockErrors":
			w.Write([]byte(`{"success":{"` + selfID + `":[]},"error":{}}`))
		case "/v2/GetNodeStatistics":
			w.Write([]byte(`{"success":{"` + selfID + `":{"freeform":"","blockManagerStats":{"rcEntries":10,"resyncQueueLen":0,"resyncErrors":0},"tableStats":[]}},"error":{}}`))
		case "/v2/ListWorkers":
			w.Write([]byte(`{"success":{"` + selfID + `":[{"id":1,"name":"Block scrub worker","state":"idle","errors":0,"consecutiveErrors":0,"persistentErrors":0}]},"error":{}}`))
		case "/metrics":
			w.Write([]byte("block_corruption_counter 0\nblock_ram_buffer_free_kb 1024\n"))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	return srv, &hits, &mu
}

func TestTieredCachingTTLAndAlarmStability(t *testing.T) {
	srv, hitsPtr, mu := newMockGarageServer(t, "node-a", http.StatusOK, 0)
	defer srv.Close()

	cfg := defaultGarageConfig()
	cfg.Garage.AdminURL = srv.URL
	cfg.Garage.AdminToken = "tok"
	cfg.Garage.MetricsToken = "mtok"
	cfg.Garage.APICheckIntervalMinutes = intPtr(5)
	cfg.Garage.BucketCheckIntervalMinutes = intPtr(15)
	cfg.Alarm.Enabled = boolPtr(true)

	cache := newMemCacheStore()
	sink := newFakeAlarmSink()
	currentTime := time.Date(2026, 12, 9, 12, 0, 0, 0, time.FixedZone("TRT", 3*3600))

	deps := collectorDeps{
		serviceActive: func(string) bool { return true },
		diskProbe: func(string) (statfsResult, error) {
			return statfsResult{TotalBytes: 1000, AvailBytes: 800, UsedBytes: 200}, nil
		},
		readLMDB: func(string) (*LMDBStats, error) {
			return &LMDBStats{PageSize: 4096, FreelistPages: 10, FreelistBytes: 40960, MapSizeBytes: 1 << 30, MapUsedBytes: 1 << 20, MapUsagePct: 0.1, Status: "ok"}, nil
		},
		countRPC: func(port, warn int) RPCConnStatus {
			return RPCConnStatus{Port: port, Established: 4, WarnThreshold: warn}
		},
		alarmSink: sink,
		cache:     cache,
		now:       func() time.Time { return currentTime },
	}

	d1 := collectGarageHealthDataWithDeps(cfg, "host-a", deps)
	if d1.APICached || d1.BucketsCached {
		t.Fatalf("run 1 should not be cached: apiCached=%v bucketsCached=%v", d1.APICached, d1.BucketsCached)
	}
	if _, ok := sink.issues["garage_bucket_hot-bucket"]; !ok {
		t.Fatal("run 1 should open Redmine issue for hot-bucket")
	}
	mu.Lock()
	if (*hitsPtr)["/v2/GetClusterStatus"] != 1 || (*hitsPtr)["/v2/ListBucketsInfo"] != 1 {
		t.Fatalf("run 1 unexpected hits: %+v", *hitsPtr)
	}
	mu.Unlock()

	currentTime = currentTime.Add(2 * time.Minute)
	sink.downs = nil
	sink.ups = nil
	d2 := collectGarageHealthDataWithDeps(cfg, "host-a", deps)
	if !d2.APICached || !d2.BucketsCached {
		t.Fatalf("run 2 should use both caches: apiCached=%v bucketsCached=%v", d2.APICached, d2.BucketsCached)
	}
	if d1.IsHealthy || d2.IsHealthy {
		t.Fatalf("unhealthy bucket (95%%) must keep IsHealthy=false across cached runs: d1=%v d2=%v", d1.IsHealthy, d2.IsHealthy)
	}
	mu.Lock()
	if (*hitsPtr)["/health"] != 2 || (*hitsPtr)["/v2/GetClusterStatus"] != 1 || (*hitsPtr)["/v2/ListBucketsInfo"] != 1 {
		t.Fatalf("run 2 should only hit /health, got hits=%+v", *hitsPtr)
	}
	mu.Unlock()
	if _, ok := sink.findDown("garage_buckets"); ok {
		t.Fatal("cached run must not re-fire bucket alarm")
	}
	if _, ok := sink.issues["garage_bucket_hot-bucket"]; !ok {
		t.Fatal("cached run must preserve open Redmine issue")
	}
	rendered := RenderGarageHealthCLI(d2, "1.0.0")
	if !strings.Contains(rendered, "(cached 2m ago)") {
		t.Errorf("expected '(cached 2m ago)' in CLI output:\n%s", rendered)
	}

	currentTime = currentTime.Add(4 * time.Minute)
	d3 := collectGarageHealthDataWithDeps(cfg, "host-a", deps)
	if d3.APICached {
		t.Fatal("run 3 at t+6m should refresh medium tier")
	}
	if !d3.BucketsCached {
		t.Fatal("run 3 at t+6m should keep slow tier cached")
	}
	mu.Lock()
	if (*hitsPtr)["/v2/GetClusterStatus"] != 2 || (*hitsPtr)["/v2/ListBucketsInfo"] != 1 {
		t.Fatalf("run 3 unexpected hits: %+v", *hitsPtr)
	}
	mu.Unlock()

	currentTime = currentTime.Add(10 * time.Minute)
	d4 := collectGarageHealthDataWithDeps(cfg, "host-a", deps)
	if d4.APICached || d4.BucketsCached {
		t.Fatalf("run 4 at t+16m should refresh both tiers: api=%v buckets=%v", d4.APICached, d4.BucketsCached)
	}
	mu.Lock()
	if (*hitsPtr)["/v2/GetClusterStatus"] != 3 || (*hitsPtr)["/v2/ListBucketsInfo"] != 2 {
		t.Fatalf("run 4 unexpected hits: %+v", *hitsPtr)
	}
	mu.Unlock()
}

func TestZeroIntervalDisablesCaching(t *testing.T) {
	srv, hitsPtr, mu := newMockGarageServer(t, "node-a", http.StatusOK, 0)
	defer srv.Close()

	cfg := defaultGarageConfig()
	cfg.Garage.AdminURL = srv.URL
	cfg.Garage.AdminToken = "tok"
	cfg.Garage.APICheckIntervalMinutes = intPtr(0)
	cfg.Garage.BucketCheckIntervalMinutes = intPtr(0)
	cfg.Alarm.Enabled = boolPtr(false)

	deps := collectorDeps{
		serviceActive: func(string) bool { return true },
		diskProbe:     defaultDiskProbe,
		readLMDB:      ReadLMDBStats,
		countRPC: func(port, warn int) RPCConnStatus {
			return RPCConnStatus{Port: port, Established: 2, WarnThreshold: warn}
		},
		alarmSink: newFakeAlarmSink(),
		cache:     newMemCacheStore(),
		now:       time.Now,
	}

	collectGarageHealthDataWithDeps(cfg, "host-a", deps)
	collectGarageHealthDataWithDeps(cfg, "host-a", deps)

	mu.Lock()
	defer mu.Unlock()
	if (*hitsPtr)["/v2/GetClusterStatus"] != 2 || (*hitsPtr)["/v2/ListBucketsInfo"] != 2 {
		t.Fatalf("expected 2 fresh calls with interval=0, got %+v", *hitsPtr)
	}
}

func TestNonLeaderSkipsLayoutAndListBucketsInfo(t *testing.T) {
	srv, hitsPtr, mu := newMockGarageServer(t, "node-b", http.StatusOK, 0)
	defer srv.Close()

	cfg := defaultGarageConfig()
	cfg.Garage.AdminURL = srv.URL
	cfg.Garage.AdminToken = "tok"
	cfg.Garage.ClusterRole = "auto"
	cfg.Garage.APICheckIntervalMinutes = intPtr(0)
	cfg.Garage.BucketCheckIntervalMinutes = intPtr(0)
	cfg.Alarm.Enabled = boolPtr(true)

	deps := collectorDeps{
		serviceActive: func(string) bool { return true },
		diskProbe:     defaultDiskProbe,
		readLMDB:      ReadLMDBStats,
		countRPC: func(port, warn int) RPCConnStatus {
			return RPCConnStatus{Port: port, Established: 2, WarnThreshold: warn}
		},
		alarmSink: newFakeAlarmSink(),
		cache:     newMemCacheStore(),
		now:       time.Now,
	}

	data := collectGarageHealthDataWithDeps(cfg, "host-b", deps)
	if data.IsLeader {
		t.Fatalf("node-b should be follower, leader=%q", data.LeaderNodeID)
	}

	mu.Lock()
	defer mu.Unlock()
	for _, forbidden := range []string{"/v2/ListBucketsInfo", "/v2/GetClusterLayout", "/v2/GetClusterLayoutHistory"} {
		if (*hitsPtr)[forbidden] != 0 {
			t.Errorf("non-leader called %s (%d times), want 0", forbidden, (*hitsPtr)[forbidden])
		}
	}
	if (*hitsPtr)["/v2/GetClusterStatus"] != 1 {
		t.Errorf("non-leader should still call GetClusterStatus, got %d", (*hitsPtr)["/v2/GetClusterStatus"])
	}
}

func TestBackpressureOnHealthFailureAndHighLatency(t *testing.T) {
	t.Run("non-200 health skips all heavy API calls", func(t *testing.T) {
		srv, hitsPtr, mu := newMockGarageServer(t, "node-a", http.StatusServiceUnavailable, 0)
		defer srv.Close()

		cfg := defaultGarageConfig()
		cfg.Garage.AdminURL = srv.URL
		cfg.Garage.AdminToken = "tok"
		cfg.Garage.MetricsToken = "mtok"
		cfg.Alarm.Enabled = boolPtr(true)

		sink := newFakeAlarmSink()
		sink.issues["garage_bucket_existing"] = "88"
		rpcCalled := false

		deps := collectorDeps{
			serviceActive: func(string) bool { return true },
			diskProbe:     defaultDiskProbe,
			readLMDB:      ReadLMDBStats,
			countRPC: func(port, warn int) RPCConnStatus {
				rpcCalled = true
				return RPCConnStatus{Port: port, Established: 200, WarnThreshold: warn, Exceeded: true}
			},
			alarmSink: sink,
			cache:     newMemCacheStore(),
			now:       time.Now,
		}

		data := collectGarageHealthDataWithDeps(cfg, "host-a", deps)
		if !data.APIBackpressure {
			t.Fatal("expected APIBackpressure=true on 503 /health")
		}
		if !rpcCalled {
			t.Fatal("fast-tier RPC check should still run during backpressure")
		}
		if _, ok := sink.findDown("garage_health"); !ok {
			t.Fatal("expected garage_health alarm on 503")
		}
		if _, ok := sink.findDown("garage_rpc_conn"); ok {
			t.Fatal("retired garage_rpc_conn must not fire alarm")
		}
		if !data.RPCConn.Exceeded {
			t.Fatal("fast-tier RPCConn.Exceeded should still be collected for UI during backpressure")
		}
		if _, ok := sink.issues["garage_bucket_existing"]; !ok {
			t.Fatal("backpressure must not close existing Redmine issues")
		}

		mu.Lock()
		defer mu.Unlock()
		for path, count := range *hitsPtr {
			if path != "/health" && count > 0 {
				t.Errorf("backpressure should skip %s, but got %d hits", path, count)
			}
		}
	})

	t.Run("latency above health_crit_ms triggers backpressure", func(t *testing.T) {
		srv, hitsPtr, mu := newMockGarageServer(t, "node-a", http.StatusOK, 60*time.Millisecond)
		defer srv.Close()

		cfg := defaultGarageConfig()
		cfg.Garage.AdminURL = srv.URL
		cfg.Garage.AdminToken = "tok"
		cfg.Garage.MetricsToken = "mtok"
		cfg.Garage.Thresholds.HealthWarnMs = 10
		cfg.Garage.Thresholds.HealthCritMs = 30
		cfg.Alarm.Enabled = boolPtr(true)

		sink := newFakeAlarmSink()
		deps := collectorDeps{
			serviceActive: func(string) bool { return true },
			diskProbe:     defaultDiskProbe,
			readLMDB:      ReadLMDBStats,
			countRPC: func(port, warn int) RPCConnStatus {
				return RPCConnStatus{Port: port, Established: 5, WarnThreshold: warn}
			},
			alarmSink: sink,
			cache:     newMemCacheStore(),
			now:       time.Now,
		}

		data := collectGarageHealthDataWithDeps(cfg, "host-a", deps)
		if !data.APIBackpressure {
			t.Fatalf("expected APIBackpressure=true when latency %.1fms >= crit 30ms", data.HealthAPI.LatencyMs)
		}
		if data.HealthAPI.Status != "critical" {
			t.Errorf("HealthAPI.Status = %q, want critical", data.HealthAPI.Status)
		}
		if _, ok := sink.findDown("garage_health"); !ok {
			t.Fatal("expected garage_health critical alarm")
		}

		mu.Lock()
		defer mu.Unlock()
		for path, count := range *hitsPtr {
			if path != "/health" && count > 0 {
				t.Errorf("latency backpressure should skip %s, but got %d hits", path, count)
			}
		}

		rendered := RenderGarageHealthCLI(data, "1.0.0")
		if !strings.Contains(rendered, "skipped (backpressure)") {
			t.Errorf("expected backpressure notice in CLI output:\n%s", rendered)
		}
	})
}

func TestTransientClusterStatusErrorDoesNotClearLeaderOrCacheError(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/health":
			w.WriteHeader(http.StatusOK)
		case "/v2/GetNodeInfo":
			w.Write([]byte(`{"success":{"node-a":{"nodeId":"node-a","garageVersion":"v2.6.0","dbEngine":"lmdb","hostname":"host-a"}},"error":{}}`))
		case "/v2/GetClusterHealth":
			w.Write([]byte(`{"status":"healthy","knownNodes":2,"connectedNodes":2,"storageNodes":2,"storageNodesUp":2,"partitions":256,"partitionsQuorum":256,"partitionsAllOk":256}`))
		case "/v2/GetClusterStatus":
			w.WriteHeader(http.StatusInternalServerError)
			w.Write([]byte("transient cluster status error"))
		case "/v2/ListBlockErrors":
			w.Write([]byte(`{"success":{"node-a":[]},"error":{}}`))
		case "/v2/GetNodeStatistics":
			w.Write([]byte(`{"success":{"node-a":{"freeform":"","blockManagerStats":{"rcEntries":1,"resyncQueueLen":0,"resyncErrors":0},"tableStats":[]}},"error":{}}`))
		case "/v2/ListWorkers":
			w.Write([]byte(`{"success":{"node-a":[]},"error":{}}`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	cfg := defaultGarageConfig()
	cfg.Garage.AdminURL = srv.URL
	cfg.Garage.AdminToken = "tok"
	cfg.Alarm.Enabled = boolPtr(true)

	cache := newMemCacheStore()
	sink := newFakeAlarmSink()
	deps := collectorDeps{
		serviceActive: func(string) bool { return true },
		diskProbe:     defaultDiskProbe,
		readLMDB:      ReadLMDBStats,
		countRPC: func(port, warn int) RPCConnStatus {
			return RPCConnStatus{Port: port, Established: 4, WarnThreshold: warn}
		},
		alarmSink: sink,
		cache:     cache,
		now:       time.Now,
	}

	collectGarageHealthDataWithDeps(cfg, "host-a", deps)

	for _, cleared := range sink.cleared {
		for _, clusterKey := range clusterAlarmKeys {
			if cleared == clusterKey {
				t.Fatalf("transient GetClusterStatus failure must not clear cluster alarm key %q, cleared=%v", clusterKey, sink.cleared)
			}
		}
	}
	if _, _, _, found, _ := cache.Get(cacheKeyAPI); found {
		t.Fatal("failed GetClusterStatus response must not be cached in health.db")
	}
}

func TestClusterRoleOverrideAppliesOnCachedAPI(t *testing.T) {
	srv, hitsPtr, mu := newMockGarageServer(t, "node-a", http.StatusOK, 0)
	defer srv.Close()

	cfg := defaultGarageConfig()
	cfg.Garage.AdminURL = srv.URL
	cfg.Garage.AdminToken = "tok"
	cfg.Garage.APICheckIntervalMinutes = intPtr(5)
	cfg.Garage.BucketCheckIntervalMinutes = intPtr(0)
	cfg.Alarm.Enabled = boolPtr(false)

	cache := newMemCacheStore()
	currentTime := time.Date(2026, 12, 9, 12, 0, 0, 0, time.UTC)
	deps := collectorDeps{
		serviceActive: func(string) bool { return true },
		diskProbe:     defaultDiskProbe,
		readLMDB:      ReadLMDBStats,
		countRPC: func(port, warn int) RPCConnStatus {
			return RPCConnStatus{Port: port, Established: 4, WarnThreshold: warn}
		},
		alarmSink: newFakeAlarmSink(),
		cache:     cache,
		now:       func() time.Time { return currentTime },
	}

	d1 := collectGarageHealthDataWithDeps(cfg, "host-a", deps)
	if !d1.IsLeader {
		t.Fatal("run 1 should elect node-a as leader")
	}

	currentTime = currentTime.Add(1 * time.Minute)
	cfg.Garage.ClusterRole = "local"
	d2 := collectGarageHealthDataWithDeps(cfg, "host-a", deps)
	if !d2.APICached {
		t.Fatal("run 2 should hit warm API cache")
	}
	if d2.IsLeader {
		t.Fatal("cluster_role=local must override cached IsLeader=true")
	}
	mu.Lock()
	bktHits := (*hitsPtr)["/v2/ListBucketsInfo"]
	mu.Unlock()
	if bktHits != 1 {
		t.Errorf("cluster_role=local should skip ListBucketsInfo on run 2, got %d total hits", bktHits)
	}
}

func TestCacheAgeAcrossUTCSQLiteAndLocalTZ(t *testing.T) {
	ist := time.FixedZone("Europe/Istanbul", 3*3600)
	cachedAtUTC := time.Date(2026, 12, 9, 11, 0, 0, 0, time.UTC)
	checkedAtIST := time.Date(2026, 12, 9, 14, 2, 0, 0, ist)

	got := formatCacheSuffix(true, &cachedAtUTC, checkedAtIST)
	if got != " (cached 2m ago)" {
		t.Fatalf("formatCacheSuffix(UTC vs UTC+3) = %q, want ' (cached 2m ago)'", got)
	}
}
