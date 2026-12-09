//go:build linux

package garageHealth

import (
	"fmt"
	"math"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

type alarmCall struct {
	identifier string
	service    string
	message    string
	noInterval bool
}

type fakeAlarmSink struct {
	downs      []alarmCall
	ups        []alarmCall
	cleared    []string
	issues     map[string]string
	subjects   map[string]string
	createMsgs map[string]string
	updateMsgs map[string][]string
	percents   map[string]float64
	clearedPct []string
	closed     map[string]string
	state      map[string]bool
	counters   map[string]float64
	nextID     int
	redmineOK  bool
}

func newFakeAlarmSink() *fakeAlarmSink {
	return &fakeAlarmSink{
		issues:     make(map[string]string),
		subjects:   make(map[string]string),
		createMsgs: make(map[string]string),
		updateMsgs: make(map[string][]string),
		percents:   make(map[string]float64),
		closed:     make(map[string]string),
		state:      make(map[string]bool),
		counters:   make(map[string]float64),
		nextID:     100,
		redmineOK:  true,
	}
}

func (f *fakeAlarmSink) AlarmDown(identifier, service, message string, noInterval bool, _ float64) {
	f.downs = append(f.downs, alarmCall{identifier: identifier, service: service, message: message, noInterval: noInterval})
}

func (f *fakeAlarmSink) AlarmUp(identifier, service, message string, noInterval bool, _ float64) {
	f.ups = append(f.ups, alarmCall{identifier: identifier, service: service, message: message, noInterval: noInterval})
}

func (f *fakeAlarmSink) ClearAlarmState(service string) {
	f.cleared = append(f.cleared, service)
}

func (f *fakeAlarmSink) IssueCheckDown(service, subject, message string) {
	if _, exists := f.issues[service]; !exists && f.redmineOK {
		f.nextID++
		f.issues[service] = fmt.Sprintf("%d", f.nextID)
		f.createMsgs[service] = message
	}
	f.subjects[service] = subject
	delete(f.closed, service)
}

func (f *fakeAlarmSink) IssueCheckDownOnIncrease(service, subject, createMessage, updateMessage, partition string, currentPct float64) {
	key := service + "\x00" + partition
	if _, exists := f.issues[service]; !exists {
		if f.redmineOK {
			f.nextID++
			f.issues[service] = fmt.Sprintf("%d", f.nextID)
		}
		f.subjects[service] = subject
		f.createMsgs[service] = createMessage
		f.percents[key] = currentPct
		delete(f.closed, service)
		return
	}
	f.subjects[service] = subject
	prev, found := f.percents[key]
	if !found || math.Round(currentPct) > math.Round(prev) {
		f.updateMsgs[service] = append(f.updateMsgs[service], updateMessage)
		f.percents[key] = currentPct
	}
}

func (f *fakeAlarmSink) IssueLastReportedPercent(service, partition string) (float64, bool) {
	v, ok := f.percents[service+"\x00"+partition]
	return v, ok
}

func (f *fakeAlarmSink) IssueClearPercentTracking(service string) {
	f.clearedPct = append(f.clearedPct, service)
	prefix := service + "\x00"
	for k := range f.percents {
		if strings.HasPrefix(k, prefix) {
			delete(f.percents, k)
		}
	}
}

func (f *fakeAlarmSink) IssueCheckUp(service, message string) {
	if _, exists := f.issues[service]; exists {
		delete(f.issues, service)
		f.closed[service] = message
	}
}

func (f *fakeAlarmSink) IssueShow(service string) string {
	return f.issues[service]
}

func (f *fakeAlarmSink) IssueTrackedServices(prefix string) []string {
	var out []string
	for k := range f.issues {
		if strings.HasPrefix(k, prefix) {
			out = append(out, k)
		}
	}
	return out
}

func (f *fakeAlarmSink) RedmineDisplayURL() string {
	return "https://destek.example.com"
}

func (f *fakeAlarmSink) GetState(key string) bool {
	return f.state[key]
}

func (f *fakeAlarmSink) SetState(key string, active bool) {
	if active {
		f.state[key] = true
	} else {
		delete(f.state, key)
	}
}

func (f *fakeAlarmSink) GetCounter(key string) (float64, bool) {
	v, ok := f.counters[key]
	return v, ok
}

func (f *fakeAlarmSink) SetCounter(key string, val float64) {
	f.counters[key] = val
}

func (f *fakeAlarmSink) findDown(service string) (alarmCall, bool) {
	for _, c := range f.downs {
		if c.service == service {
			return c, true
		}
	}
	return alarmCall{}, false
}

func (f *fakeAlarmSink) findUp(service string) (alarmCall, bool) {
	for _, c := range f.ups {
		if c.service == service {
			return c, true
		}
	}
	return alarmCall{}, false
}

func boolPtr(b bool) *bool    { return &b }
func u64Ptr(v uint64) *uint64 { return &v }

func TestElectLeader(t *testing.T) {
	nodes := []NodeResp{
		{ID: "ccc", IsUp: true},
		{ID: "aaa", IsUp: false},
		{ID: "bbb", IsUp: true},
	}

	isLeader, isStandalone, leader := electLeader("auto", "bbb", nodes)
	if !isLeader || isStandalone || leader != "bbb" {
		t.Fatalf("auto lowest up node: got (%v, %v, %q), want (true, false, bbb)", isLeader, isStandalone, leader)
	}

	isLeader, isStandalone, leader = electLeader("auto", "ccc", nodes)
	if isLeader || isStandalone || leader != "bbb" {
		t.Fatalf("auto follower: got (%v, %v, %q), want (false, false, bbb)", isLeader, isStandalone, leader)
	}

	isLeader, isStandalone, leader = electLeader("leader", "ccc", nodes)
	if !isLeader || isStandalone || leader != "ccc" {
		t.Fatalf("forced leader: got (%v, %v, %q), want (true, false, ccc)", isLeader, isStandalone, leader)
	}

	isLeader, isStandalone, leader = electLeader("local", "bbb", nodes)
	if isLeader || isStandalone || leader != "" {
		t.Fatalf("forced local: got (%v, %v, %q), want (false, false, empty)", isLeader, isStandalone, leader)
	}

	single := []NodeResp{{ID: "solo-node", IsUp: true}}
	isLeader, isStandalone, leader = electLeader("auto", "solo-node", single)
	if !isLeader || !isStandalone || leader != "solo-node" {
		t.Fatalf("standalone auto: got (%v, %v, %q), want (true, true, solo-node)", isLeader, isStandalone, leader)
	}
}

func TestStandaloneSingleNodeZeroConfig(t *testing.T) {
	hits := make(map[string]int)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits[r.URL.Path]++
		switch r.URL.Path {
		case "/health":
			w.WriteHeader(http.StatusOK)
		case "/v2/GetNodeInfo":
			w.Write([]byte(`{"success":{"solo-1":{"nodeId":"solo-1","garageVersion":"v2.6.0","dbEngine":"lmdb","hostname":"customer-s3-01"}},"error":{}}`))
		case "/v2/GetClusterHealth":
			w.Write([]byte(`{"status":"healthy","knownNodes":1,"connectedNodes":1,"storageNodes":1,"storageNodesUp":1,"partitions":256,"partitionsQuorum":256,"partitionsAllOk":256}`))
		case "/v2/GetClusterStatus":
			w.Write([]byte(`{"layoutVersion":3,"nodes":[{"id":"solo-1","hostname":"customer-s3-01","garageVersion":"v2.6.0","isUp":true,"draining":false}]}`))
		case "/v2/GetClusterLayout":
			w.Write([]byte(`{"version":3,"stagedRoleChanges":[]}`))
		case "/v2/GetClusterLayoutHistory":
			w.Write([]byte(`{"currentVersion":3,"minAck":3,"versions":[{"version":3,"status":"Current","storageNodes":1,"gatewayNodes":0}]}`))
		case "/v2/ListBucketsInfo":
			w.Write([]byte(`[{"id":"b1","globalAliases":["backups"],"objects":50,"bytes":920,"quotas":{"maxSize":1000}}]`))
		case "/v2/ListBlockErrors":
			w.Write([]byte(`{"success":{"solo-1":[]},"error":{}}`))
		case "/v2/GetNodeStatistics":
			w.Write([]byte(`{"success":{"solo-1":{"freeform":"","blockManagerStats":{"rcEntries":10,"resyncQueueLen":0,"resyncErrors":0},"tableStats":[]}},"error":{}}`))
		case "/v2/ListWorkers":
			w.Write([]byte(`{"success":{"solo-1":[{"id":1,"name":"Block scrub worker","state":"idle","errors":0,"consecutiveErrors":0,"persistentErrors":0}]},"error":{}}`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	cfg := defaultGarageConfig()
	cfg.Garage.AdminURL = srv.URL
	cfg.Garage.AdminToken = "tok"
	cfg.Alarm.Enabled = boolPtr(true)

	sink := newFakeAlarmSink()
	deps := collectorDeps{
		serviceActive: func(string) bool { return true },
		diskProbe: func(string) (statfsResult, error) {
			return statfsResult{TotalBytes: 1000, AvailBytes: 800, UsedBytes: 200}, nil
		},
		readLMDB: func(string) (*LMDBStats, error) {
			return &LMDBStats{PageSize: 4096, FreelistPages: 5, FreelistBytes: 20480, MapSizeBytes: 1 << 30, MapUsedBytes: 1 << 20, MapUsagePct: 0.1, Status: "ok"}, nil
		},
		countRPC: func(port, warn int) RPCConnStatus {
			return RPCConnStatus{Port: port, Established: 0, WarnThreshold: warn}
		},
		alarmSink: sink,
		cache:     newMemCacheStore(),
	}

	data := collectGarageHealthDataWithDeps(cfg, "customer-s3-01", deps)
	if !data.IsLeader || !data.IsStandalone {
		t.Fatalf("expected IsLeader=true IsStandalone=true, got (%v, %v)", data.IsLeader, data.IsStandalone)
	}
	if hits["/v2/ListBucketsInfo"] != 1 || hits["/v2/GetClusterLayout"] != 1 || hits["/v2/GetClusterLayoutHistory"] != 1 {
		t.Fatalf("standalone node should call buckets and layout endpoints, hits=%+v", hits)
	}
	if _, ok := sink.findDown("garage_rpc_conn"); ok {
		t.Fatal("rpc_conn=0 on standalone must not fire alarm")
	}
	if _, ok := sink.findDown("garage_cluster_health"); ok {
		t.Fatal("healthy 1-node cluster must not fire cluster_health alarm")
	}

	bktAlarm, ok := sink.findDown("garage_buckets")
	if !ok {
		t.Fatal("expected garage_buckets alarm for 92% full bucket")
	}
	if bktAlarm.identifier != "" {
		t.Errorf("standalone alarm identifier = %q, want empty (host identifier)", bktAlarm.identifier)
	}
	if subj := sink.subjects["garage_bucket_backups"]; !strings.Contains(subj, "customer-s3-01") {
		t.Errorf("standalone Redmine subject = %q, want host label customer-s3-01", subj)
	}

	cfgOverride := cfg
	cfgOverride.Garage.ClusterName = "custom-s3"
	id, label := resolveClusterAlarmTarget(cfgOverride, data)
	if id != "custom-s3" || label != "custom-s3" {
		t.Errorf("standalone explicit cluster_name: got (%q, %q), want (custom-s3, custom-s3)", id, label)
	}

	multiData := &GarageHealthData{Hostname: "pve91.ist1", IsStandalone: false}
	id, label = resolveClusterAlarmTarget(cfg, multiData)
	if id != "garage-cluster" || label != "garage-cluster" {
		t.Errorf("multi-node empty cluster_name: got (%q, %q), want (garage-cluster, garage-cluster)", id, label)
	}
}

func TestBucketQuotaPerBucketRedmineAndTrackedCleanup(t *testing.T) {
	cfg := defaultGarageConfig()
	cfg.Alarm.Enabled = boolPtr(true)
	cfg.Garage.ClusterName = "mono-garage"
	cfg.Garage.BucketIgnore = []string{"ignored-bkt"}

	sink := newFakeAlarmSink()
	sink.issues["garage_bucket_deleted-bkt"] = "55"
	sink.issues["garage_bucket_recovered-bkt"] = "56"
	sink.issues["garage_bucket_ignored-bkt"] = "57"

	data := &GarageHealthData{
		Service:   ServiceStatus{Name: "garage.service", Active: true},
		HealthAPI: HealthAPIStatus{Reachable: true, StatusCode: 200, Status: "ok"},
		IsLeader:  true,
		Buckets: []BucketSummary{
			{Name: "hot-bkt", ID: "id1", Bytes: 950, MaxSize: u64Ptr(1000), SizePct: 95.4, Objects: 10},
			{Name: "below-90-bkt", ID: "id5", Bytes: 850, MaxSize: u64Ptr(1000), SizePct: 85, Objects: 10},
			{Name: "recovered-bkt", ID: "id2", Bytes: 500, MaxSize: u64Ptr(1000), SizePct: 50, Objects: 10},
			{Name: "ignored-bkt", ID: "id3", Bytes: 990, MaxSize: u64Ptr(1000), SizePct: 99, Ignored: true},
			{Name: "mpu-bkt", ID: "id4", Bytes: 100, MaxSize: u64Ptr(1000), SizePct: 10, UnfinishedMultipartUploads: 3, UnfinishedMultipartBytes: 12 * bytesPerGiB},
		},
	}

	evaluateAlarms(data, cfg, sink)

	if _, ok := sink.issues["garage_bucket_hot-bkt"]; !ok {
		t.Fatal("expected Redmine issue opened for hot-bkt")
	}
	wantSubj := "mono-garage için hot-bkt Garage bucket doluluk seviyesi %90 üstüne çıktı"
	if got := sink.subjects["garage_bucket_hot-bkt"]; got != wantSubj {
		t.Errorf("Redmine subject = %q, want %q", got, wantSubj)
	}
	if _, ok := sink.issues["garage_bucket_below-90-bkt"]; ok {
		t.Fatal("85% bucket must not open a Redmine issue under 90% threshold")
	}
	if _, ok := sink.issues["garage_bucket_ignored-bkt"]; ok {
		t.Fatal("ignored bucket Redmine issue should be closed")
	}

	wantClosed := map[string]string{
		"garage_bucket_deleted-bkt":   "mono-garage için deleted-bkt Garage bucket'ı artık mevcut değil, kapatılıyor.",
		"garage_bucket_recovered-bkt": "mono-garage için recovered-bkt Garage bucket doluluk seviyesi %90 altına indi, kapatılıyor.",
		"garage_bucket_ignored-bkt":   "mono-garage için ignored-bkt Garage bucket'ı hariç tutulduğu için kapatılıyor.",
	}
	clearedPctSet := make(map[string]bool, len(sink.clearedPct))
	for _, svc := range sink.clearedPct {
		clearedPctSet[svc] = true
	}
	for svc, wantMsg := range wantClosed {
		if got := sink.closed[svc]; got != wantMsg {
			t.Errorf("closed[%s] = %q, want %q", svc, got, wantMsg)
		}
		if !clearedPctSet[svc] {
			t.Errorf("expected IssueClearPercentTracking(%s) on close", svc)
		}
	}

	bktAlarm, ok := sink.findDown("garage_buckets")
	if !ok {
		t.Fatal("expected summary garage_buckets alarm")
	}
	if bktAlarm.identifier != "mono-garage" {
		t.Errorf("cluster alarm identifier = %q, want mono-garage", bktAlarm.identifier)
	}
	wantPrefix := "Garage bucket usage level has exceeded 90% for the following buckets;\n\n"
	if !strings.HasPrefix(bktAlarm.message, wantPrefix) {
		t.Errorf("bucket alarm prefix mismatch:\n%s", bktAlarm.message)
	}
	for _, want := range []string{"| %", "| Used", "| Total", "| Bucket", "| 95", "hot-bkt", "Redmine Issue (hot-bkt): https://destek.example.com/issues/"} {
		if !strings.Contains(bktAlarm.message, want) {
			t.Errorf("bucket alarm missing %q:\n%s", want, bktAlarm.message)
		}
	}
	if strings.Contains(bktAlarm.message, "below-90-bkt") {
		t.Errorf("85%% bucket must not appear in exceeded table:\n%s", bktAlarm.message)
	}

	if _, ok := sink.findDown("garage_multipart_uploads"); ok {
		t.Fatal("retired garage_multipart_uploads must not fire alarm")
	}
	if !data.Buckets[4].MultipartExceeded {
		t.Fatal("unfinished multipart exceeded flag should still populate for UI")
	}

	sink.downs = nil
	sink.ups = nil
	allLow := &GarageHealthData{
		Service:   ServiceStatus{Name: "garage.service", Active: true},
		HealthAPI: HealthAPIStatus{Reachable: true, StatusCode: 200, Status: "ok"},
		IsLeader:  true,
		Buckets: []BucketSummary{
			{Name: "hot-bkt", ID: "id1", Bytes: 850, MaxSize: u64Ptr(1000), SizePct: 85, Objects: 10},
		},
	}
	evaluateAlarms(allLow, cfg, sink)
	upAlarm, ok := sink.findUp("garage_buckets")
	if !ok {
		t.Fatal("expected garage_buckets recovery alarm")
	}
	if upAlarm.message != "All Garage buckets are below 90% usage." {
		t.Errorf("recovery message = %q, want %q", upAlarm.message, "All Garage buckets are below 90% usage.")
	}

	sink2 := newFakeAlarmSink()
	sink2.issues["garage_bucket_hot-bkt"] = "101"
	emptyData := &GarageHealthData{
		Service:   ServiceStatus{Name: "garage.service", Active: true},
		HealthAPI: HealthAPIStatus{Reachable: true, StatusCode: 200, Status: "ok"},
		IsLeader:  true,
		Buckets:   nil,
	}
	evaluateAlarms(emptyData, cfg, sink2)
	if _, ok := sink2.issues["garage_bucket_hot-bkt"]; !ok {
		t.Fatal("empty bucket list must not close tracked Redmine issues")
	}
}

func TestBucketPercentIncreaseRedmineUpdateAndObjectsTable(t *testing.T) {
	cfg := defaultGarageConfig()
	cfg.Alarm.Enabled = boolPtr(true)
	cfg.Garage.ClusterName = "mono-garage"
	sink := newFakeAlarmSink()

	runSize := func(pct float64) {
		sink.downs = nil
		sink.ups = nil
		data := &GarageHealthData{
			Service:   ServiceStatus{Name: "garage.service", Active: true},
			HealthAPI: HealthAPIStatus{Reachable: true, StatusCode: 200, Status: "ok"},
			IsLeader:  true,
			Buckets: []BucketSummary{
				{Name: "hot-bkt", ID: "id1", Bytes: uint64(pct * 10), MaxSize: u64Ptr(1000), SizePct: pct, Objects: 10},
			},
		}
		evaluateAlarms(data, cfg, sink)
	}

	runSize(91.2)
	createMsg := sink.createMsgs["garage_bucket_hot-bkt"]
	if strings.Contains(createMsg, "doluluk yükseldi") {
		t.Errorf("initial Redmine description must not contain delta banner: %s", createMsg)
	}
	if !strings.Contains(createMsg, "| 91") || !strings.Contains(createMsg, "hot-bkt") {
		t.Errorf("initial Redmine description missing expected table row:\n%s", createMsg)
	}
	if len(sink.updateMsgs["garage_bucket_hot-bkt"]) != 0 {
		t.Fatalf("initial run must not post update notes, got %v", sink.updateMsgs["garage_bucket_hot-bkt"])
	}

	runSize(91.4)
	if len(sink.updateMsgs["garage_bucket_hot-bkt"]) != 0 {
		t.Fatalf("same rounded percent (91 -> 91) must not post update note, got %v", sink.updateMsgs["garage_bucket_hot-bkt"])
	}

	runSize(94.0)
	updates := sink.updateMsgs["garage_bucket_hot-bkt"]
	if len(updates) != 1 {
		t.Fatalf("expected 1 update note on 91 -> 94 increase, got %d (%v)", len(updates), updates)
	}
	wantDelta := "**hot-bkt bucket'ı için doluluk yükseldi: %91 → %94**\n"
	if !strings.HasPrefix(updates[0], wantDelta) {
		t.Errorf("update note prefix = %q, want prefix %q", updates[0], wantDelta)
	}
	if !strings.Contains(updates[0], "| 94") || !strings.Contains(updates[0], "| Bucket") {
		t.Errorf("update note missing table:\n%s", updates[0])
	}

	objSink := newFakeAlarmSink()
	objData := &GarageHealthData{
		Service:   ServiceStatus{Name: "garage.service", Active: true},
		HealthAPI: HealthAPIStatus{Reachable: true, StatusCode: 200, Status: "ok"},
		IsLeader:  true,
		Buckets: []BucketSummary{
			{Name: "obj-bkt", ID: "id2", Bytes: 2048, Objects: 920, MaxObjects: u64Ptr(1000), ObjectsPct: 92.4},
		},
	}
	evaluateAlarms(objData, cfg, objSink)
	alarm, ok := objSink.findDown("garage_buckets")
	if !ok {
		t.Fatal("expected garage_buckets alarm for objects-only quota breach")
	}
	for _, want := range []string{"| 92", "920 objs", "1000 objs", "obj-bkt"} {
		if !strings.Contains(alarm.message, want) {
			t.Errorf("objects-only bucket table missing %q:\n%s", want, alarm.message)
		}
	}
	wantObjSubj := "mono-garage için obj-bkt Garage bucket doluluk seviyesi %90 üstüne çıktı"
	if got := objSink.subjects["garage_bucket_obj-bkt"]; got != wantObjSubj {
		t.Errorf("objects-only Redmine subject = %q, want %q", got, wantObjSubj)
	}
}

func TestFollowerClearsClusterAlarmsAndSkipsRedmine(t *testing.T) {
	cfg := defaultGarageConfig()
	cfg.Alarm.Enabled = boolPtr(true)
	sink := newFakeAlarmSink()
	sink.issues["garage_bucket_existing"] = "77"

	data := &GarageHealthData{
		Service:   ServiceStatus{Name: "garage.service", Active: true},
		HealthAPI: HealthAPIStatus{Reachable: true, StatusCode: 200, Status: "ok"},
		IsLeader:  false,
		Cluster: &ClusterStatus{
			Health: &ClusterHealthSummary{Status: "unavailable", Partitions: 256, PartitionsQuorum: 100, StorageNodes: 4, StorageNodesUp: 2},
			Nodes: []NodeSummary{
				{ID: "node-a", IsUp: true},
				{ID: "node-b", IsUp: true},
			},
		},
		Buckets: []BucketSummary{
			{Name: "hot-bkt", ID: "id1", Bytes: 950, MaxSize: u64Ptr(1000), SizePct: 95},
		},
	}

	evaluateAlarms(data, cfg, sink)

	for _, key := range clusterAlarmKeys {
		found := false
		for _, cleared := range sink.cleared {
			if cleared == key {
				found = true
				break
			}
		}
		if !found {
			t.Errorf("follower did not clear cluster alarm key %q, cleared=%v", key, sink.cleared)
		}
	}
	if _, ok := sink.findDown("garage_cluster_health"); ok {
		t.Fatal("follower must not fire cluster health alarm")
	}
	if _, ok := sink.issues["garage_bucket_hot-bkt"]; ok {
		t.Fatal("follower must not open bucket Redmine issue")
	}
	if _, ok := sink.closed["garage_bucket_existing"]; ok {
		t.Fatal("follower must not close existing Redmine issues")
	}
}

func TestLocalAlarmsBlockErrorsFreelistAndDiskEIO(t *testing.T) {
	cfg := defaultGarageConfig()
	cfg.Alarm.Enabled = boolPtr(true)
	sink := newFakeAlarmSink()
	sink.counters["counter:block_corruption"] = 0
	sink.counters["counter:block_errors_ref"] = 0

	data := &GarageHealthData{
		Service:   ServiceStatus{Name: "garage.service", Active: true},
		HealthAPI: HealthAPIStatus{Reachable: true, StatusCode: 200, LatencyMs: 650, Status: "warning"},
		LMDB: &LMDBStats{
			DataPath:      "/var/lib/garage/meta/db.lmdb/data.mdb",
			FreelistPages: 4096,
			FreelistBytes: 16 * bytesPerMiB,
			MapSizeBytes:  1000,
			MapUsedBytes:  920,
			MapUsagePct:   92.0,
		},
		Disks: []DiskStatus{
			{Role: "data", Path: "/mnt/garage/disk1", Accessible: false, Status: "critical", Error: "input/output error"},
		},
		BlockErrors: &BlockErrorSummary{Total: 10, Referenced: 1, Unreferenced: 9},
		Metrics:     &PrometheusMetrics{Available: true, BlockCorruptionCounter: 1},
		RPCConn:     RPCConnStatus{Port: 3901, Established: 1200, WarnThreshold: 1000, Exceeded: true},
		IsLeader:    false,
	}

	evaluateAlarms(data, cfg, sink)

	if c, ok := sink.findDown("garage_lmdb_freelist"); !ok || !strings.Contains(c.message, "[CRITICAL]") {
		t.Errorf("expected CRITICAL freelist alarm, got %+v, ok=%v", c, ok)
	}
	if c, ok := sink.findDown("garage_lmdb_map"); !ok || !strings.Contains(c.message, "[CRITICAL]") {
		t.Errorf("expected CRITICAL map alarm, got %+v, ok=%v", c, ok)
	}
	if c, ok := sink.findDown("garage_disk_data_mnt-garage-disk1"); !ok || !c.noInterval {
		t.Errorf("expected immediate (noInterval) disk EIO alarm, got %+v, ok=%v", c, ok)
	}
	if c, ok := sink.findDown("garage_block_errors_ref"); !ok || !c.noInterval {
		t.Errorf("expected immediate referenced block error delta alarm, got %+v, ok=%v", c, ok)
	}
	if _, ok := sink.findDown("garage_block_errors_unref"); ok {
		t.Error("retired garage_block_errors_unref must not fire alarm")
	}
	if c, ok := sink.findDown("garage_block_corruption"); !ok || !c.noInterval {
		t.Errorf("expected immediate block corruption alarm, got %+v, ok=%v", c, ok)
	}
	if _, ok := sink.findDown("garage_rpc_conn"); ok {
		t.Error("retired garage_rpc_conn must not fire alarm")
	}
	if _, ok := sink.findDown("garage_health"); ok {
		t.Error("500-1999ms /health warning must not fire alarm")
	}
}

func TestCollectEndToEndAndRenderCLI(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/health":
			w.WriteHeader(http.StatusOK)
		case "/v2/GetNodeInfo":
			w.Write([]byte(`{"success":{"node-01":{"nodeId":"node-01","garageVersion":"v2.6.0","dbEngine":"lmdb","hostname":"pve91.ist1"}},"error":{}}`))
		case "/v2/GetClusterHealth":
			w.Write([]byte(`{"status":"healthy","knownNodes":1,"connectedNodes":1,"storageNodes":1,"storageNodesUp":1,"partitions":256,"partitionsQuorum":256,"partitionsAllOk":256}`))
		case "/v2/GetClusterStatus":
			w.Write([]byte(`{"layoutVersion":5,"nodes":[{"id":"node-01","hostname":"pve91.ist1","garageVersion":"v2.6.0","isUp":true,"draining":false}]}`))
		case "/v2/GetClusterLayout":
			w.Write([]byte(`{"version":5,"stagedRoleChanges":[]}`))
		case "/v2/GetClusterLayoutHistory":
			w.Write([]byte(`{"currentVersion":5,"minAck":5,"versions":[{"version":5,"status":"Current","storageNodes":1,"gatewayNodes":0}]}`))
		case "/v2/ListBucketsInfo":
			w.Write([]byte(`[{"id":"b1","globalAliases":["media"],"objects":50,"bytes":500,"quotas":{"maxSize":1000}}]`))
		case "/v2/ListBlockErrors":
			w.Write([]byte(`{"success":{"node-01":[]},"error":{}}`))
		case "/v2/GetNodeStatistics":
			w.Write([]byte(`{"success":{"node-01":{"freeform":"","blockManagerStats":{"rcEntries":10,"resyncQueueLen":0,"resyncErrors":0},"tableStats":[]}},"error":{}}`))
		case "/v2/ListWorkers":
			w.Write([]byte(`{"success":{"node-01":[{"id":1,"name":"Block scrub worker","state":"idle","errors":0,"consecutiveErrors":0,"persistentErrors":0}]},"error":{}}`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	cfg := defaultGarageConfig()
	cfg.Garage.AdminURL = srv.URL
	cfg.Garage.AdminToken = "tok"
	cfg.Alarm.Enabled = boolPtr(true)

	sink := newFakeAlarmSink()
	deps := collectorDeps{
		serviceActive: func(string) bool { return true },
		diskProbe: func(string) (statfsResult, error) {
			return statfsResult{TotalBytes: 1000, AvailBytes: 800, UsedBytes: 200}, nil
		},
		readLMDB: func(string) (*LMDBStats, error) {
			return &LMDBStats{PageSize: 4096, FreelistPages: 10, FreelistBytes: 40960, MapSizeBytes: 1 << 30, MapUsedBytes: 1 << 20, MapUsagePct: 0.1, Status: "ok"}, nil
		},
		countRPC: func(port, warn int) RPCConnStatus {
			return RPCConnStatus{Port: port, Established: 6, WarnThreshold: warn}
		},
		alarmSink: sink,
		cache:     newMemCacheStore(),
	}

	data := collectGarageHealthDataWithDeps(cfg, "pve91.ist1", deps)
	if !data.IsHealthy {
		t.Fatalf("expected healthy data, downs=%+v", sink.downs)
	}
	if !data.IsLeader || data.LeaderNodeID != "node-01" {
		t.Fatalf("expected node-01 to be elected leader, got isLeader=%v leader=%q", data.IsLeader, data.LeaderNodeID)
	}

	rendered := RenderGarageHealthCLI(data, "1.0.0")
	for _, want := range []string{"monokit garageHealth", "Garage Node", "Cluster Health", "Buckets (1)", "media"} {
		if !strings.Contains(rendered, want) {
			t.Errorf("CLI output missing %q:\n%s", want, rendered)
		}
	}
}

func TestPeerNullFieldsVersionAndUI(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/health":
			w.WriteHeader(http.StatusOK)
		case "/v2/GetNodeInfo":
			w.Write([]byte(`{"success":{"1111111111111111":{"nodeId":"1111111111111111","garageVersion":"v2.6.0","dbEngine":"lmdb","hostname":"mg-rt-c3"}},"error":{}}`))
		case "/v2/GetClusterHealth":
			w.Write([]byte(`{"status":"healthy","knownNodes":3,"connectedNodes":3,"storageNodes":3,"storageNodesUp":3,"partitions":256,"partitionsQuorum":256,"partitionsAllOk":256}`))
		case "/v2/GetClusterStatus":
			w.Write([]byte(`{"layoutVersion":1,"nodes":[` +
				`{"id":"1111111111111111","hostname":"mg-rt-c3","garageVersion":"v2.6.0","isUp":true,"draining":false,"dataPartition":{"available":373,"total":1000},"metadataPartition":{"available":373,"total":1000}},` +
				`{"id":"5f810615e36c2582deadbeef","hostname":null,"garageVersion":null,"isUp":true,"draining":false,"dataPartition":null,"metadataPartition":null},` +
				`{"id":"f244ab1ea9955cc6deadbeef","hostname":null,"garageVersion":"v2.6.0","isUp":true,"draining":false,"dataPartition":null,"metadataPartition":null},` +
				`{"id":"ff44ab1ea9955cc6deadbeef","hostname":"data-only","garageVersion":null,"isUp":true,"draining":false,"dataPartition":{"available":600,"total":1000},"metadataPartition":null}` +
				`]}`))
		case "/v2/GetClusterLayout":
			w.Write([]byte(`{"version":1,"stagedRoleChanges":[]}`))
		case "/v2/GetClusterLayoutHistory":
			w.Write([]byte(`{"currentVersion":1,"minAck":1,"versions":[{"version":1,"status":"Current","storageNodes":3,"gatewayNodes":0}]}`))
		case "/v2/ListBucketsInfo":
			w.Write([]byte(`[]`))
		case "/v2/ListBlockErrors":
			w.Write([]byte(`{"success":{"1111111111111111":[]},"error":{}}`))
		case "/v2/GetNodeStatistics":
			w.Write([]byte(`{"success":{"1111111111111111":{"freeform":"","blockManagerStats":{"rcEntries":1,"resyncQueueLen":0,"resyncErrors":0},"tableStats":[]}},"error":{}}`))
		case "/v2/ListWorkers":
			w.Write([]byte(`{"success":{"1111111111111111":[]},"error":{}}`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	cfg := defaultGarageConfig()
	cfg.Garage.AdminURL = srv.URL
	cfg.Garage.AdminToken = "tok"
	cfg.Alarm.Enabled = boolPtr(true)

	sink := newFakeAlarmSink()
	deps := collectorDeps{
		serviceActive: func(string) bool { return true },
		diskProbe:     defaultDiskProbe,
		readLMDB:      ReadLMDBStats,
		countRPC: func(port, warn int) RPCConnStatus {
			return RPCConnStatus{Port: port, Established: 4, WarnThreshold: warn}
		},
		alarmSink: sink,
		cache:     newMemCacheStore(),
	}

	data := collectGarageHealthDataWithDeps(cfg, "mg-rt-c3", deps)
	if data.Cluster == nil {
		t.Fatal("expected cluster status")
	}
	if data.Cluster.VersionMismatch {
		t.Fatalf("null peer version must not trigger VersionMismatch, versions=%v", data.Cluster.Versions)
	}
	if _, ok := sink.findDown("garage_cluster_versions"); ok {
		t.Fatal("null peer version must not emit garage_cluster_versions alarm")
	}
	if data.Cluster.Nodes[1].DataUsedPct != nil || data.Cluster.Nodes[1].MetaUsedPct != nil {
		t.Fatalf("null peer partitions must stay nil, got data=%v meta=%v", data.Cluster.Nodes[1].DataUsedPct, data.Cluster.Nodes[1].MetaUsedPct)
	}

	rendered := RenderGarageHealthCLI(data, "1.0.0")
	if strings.Contains(rendered, "(,") || strings.Contains(rendered, "data 0.0%") || strings.Contains(rendered, "meta 0.0%") || strings.Contains(rendered, "()") {
		t.Errorf("CLI output contains malformed/fake node metadata:\n%s", rendered)
	}
	for _, want := range []string{
		"up (v2.6.0, data 62.7%, meta 62.7%)",
		"Node 5f810615e36c2582",
		"up (v2.6.0)",
		"up (data 40.0%)",
	} {
		if !strings.Contains(rendered, want) {
			t.Errorf("CLI output missing %q:\n%s", want, rendered)
		}
	}
}

func TestAdminAPIFailureAlarmAndUIErrors(t *testing.T) {
	failAuth := true
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/health" {
			w.WriteHeader(http.StatusOK)
			return
		}
		if failAuth {
			w.WriteHeader(http.StatusForbidden)
			w.Write([]byte("invalid admin token"))
			return
		}
		switch r.URL.Path {
		case "/v2/GetNodeInfo":
			w.Write([]byte(`{"success":{"solo-1":{"nodeId":"solo-1","garageVersion":"v2.6.0","dbEngine":"lmdb","hostname":"host-1"}},"error":{}}`))
		case "/v2/GetClusterHealth":
			w.Write([]byte(`{"status":"healthy","knownNodes":1,"connectedNodes":1,"storageNodes":1,"storageNodesUp":1,"partitions":256,"partitionsQuorum":256,"partitionsAllOk":256}`))
		case "/v2/GetClusterStatus":
			w.Write([]byte(`{"layoutVersion":1,"nodes":[{"id":"solo-1","hostname":"host-1","garageVersion":"v2.6.0","isUp":true,"draining":false}]}`))
		case "/v2/GetClusterLayout":
			w.Write([]byte(`{"version":1,"stagedRoleChanges":[]}`))
		case "/v2/GetClusterLayoutHistory":
			w.Write([]byte(`{"currentVersion":1,"minAck":1,"versions":[{"version":1,"status":"Current","storageNodes":1,"gatewayNodes":0}]}`))
		case "/v2/ListBucketsInfo":
			w.Write([]byte(`[]`))
		case "/v2/ListBlockErrors":
			w.Write([]byte(`{"success":{"solo-1":[]},"error":{}}`))
		case "/v2/GetNodeStatistics":
			w.Write([]byte(`{"success":{"solo-1":{"freeform":"","blockManagerStats":{"rcEntries":1,"resyncQueueLen":0,"resyncErrors":0},"tableStats":[]}},"error":{}}`))
		case "/v2/ListWorkers":
			w.Write([]byte(`{"success":{"solo-1":[]},"error":{}}`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	cfg := defaultGarageConfig()
	cfg.Garage.AdminURL = srv.URL
	cfg.Garage.AdminToken = "bad-tok"
	cfg.Alarm.Enabled = boolPtr(true)

	sink := newFakeAlarmSink()
	deps := collectorDeps{
		serviceActive: func(string) bool { return true },
		diskProbe:     defaultDiskProbe,
		readLMDB:      ReadLMDBStats,
		countRPC: func(port, warn int) RPCConnStatus {
			return RPCConnStatus{Port: port, Established: 0, WarnThreshold: warn}
		},
		alarmSink: sink,
		cache:     newMemCacheStore(),
	}

	d1 := collectGarageHealthDataWithDeps(cfg, "host-1", deps)
	if d1.IsHealthy {
		t.Fatal("expected IsHealthy=false when core Admin API endpoints fail")
	}
	if d1.AdminAPIError == "" {
		t.Fatal("expected AdminAPIError populated")
	}
	if _, ok := sink.findDown("garage_admin_api"); !ok {
		t.Fatal("expected garage_admin_api alarm on 403")
	}

	rendered := RenderGarageHealthCLI(d1, "1.0.0")
	for _, want := range []string{"Admin API", "Cluster Status", "Resync / GC", "Workers", "invalid admin token"} {
		if !strings.Contains(rendered, want) {
			t.Errorf("CLI output missing error section %q:\n%s", want, rendered)
		}
	}

	failAuth = false
	sink.downs = nil
	sink.ups = nil
	d2 := collectGarageHealthDataWithDeps(cfg, "host-1", deps)
	if !d2.IsHealthy {
		t.Fatalf("expected IsHealthy=true after recovery, downs=%+v", sink.downs)
	}
	if _, ok := sink.findUp("garage_admin_api"); !ok {
		t.Fatal("expected garage_admin_api recovery alarm")
	}
}

func TestSharedPathMetadataAndDataDiskKeys(t *testing.T) {
	cfg := defaultGarageConfig()
	cfg.Alarm.Enabled = boolPtr(true)
	sink := newFakeAlarmSink()

	data := &GarageHealthData{
		Service:   ServiceStatus{Name: "garage.service", Active: true},
		HealthAPI: HealthAPIStatus{Reachable: true, StatusCode: 200, Status: "ok"},
		Disks: []DiskStatus{
			{Role: "metadata", Path: "/var/lib/garage", Accessible: false, Status: "critical", Error: "input/output error"},
			{Role: "data", Path: "/var/lib/garage", Accessible: true, Status: "critical", UsedPct: 98.0, TotalBytes: 1000, UsedBytes: 980, AvailBytes: 20},
		},
	}

	evaluateAlarms(data, cfg, sink)

	if c, ok := sink.findDown("garage_disk_metadata_var-lib-garage"); !ok || !c.noInterval {
		t.Fatalf("inaccessible metadata disk must fire immediate alarm, got %+v, ok=%v", c, ok)
	}
	if _, ok := sink.findDown("garage_disk_data_var-lib-garage"); ok {
		t.Fatal("accessible disk fullness (98%) must not fire alarm in garageHealth")
	}
	if _, ok := sink.findUp("garage_disk_data_var-lib-garage"); !ok {
		t.Fatal("accessible data disk should emit up under data-scoped key")
	}
	if data.Disks[1].Status != "critical" {
		t.Errorf("UI disk status should stay preserved, got %q", data.Disks[1].Status)
	}
}

func TestRenderCLIHandlesNilAndObjectsQuota(t *testing.T) {
	if got := RenderGarageHealthCLI(nil, "1.0.0"); got != "" {
		t.Fatalf("RenderGarageHealthCLI(nil) = %q, want empty", got)
	}

	data := &GarageHealthData{
		Version:     "1.0.0",
		LastChecked: "2026-12-09 12:00:00",
		Service:     ServiceStatus{Name: "garage.service", Active: true},
		HealthAPI:   HealthAPIStatus{Reachable: true, StatusCode: 200, Status: "ok"},
		Buckets: []BucketSummary{
			{Name: "obj-capped", Bytes: 1024, Objects: 850, MaxObjects: u64Ptr(1000), ObjectsPct: 85.0},
		},
	}
	out := RenderGarageHealthCLI(data, "1.0.0")
	if !strings.Contains(out, "850 / 1000 objs (85.0%)") {
		t.Errorf("expected object quota percentage in CLI output:\n%s", out)
	}
}

func TestBlockCorruptionCounterDelta(t *testing.T) {
	cfg := defaultGarageConfig()
	cfg.Alarm.Enabled = boolPtr(true)
	sink := newFakeAlarmSink()

	run := func(val float64) *GarageHealthData {
		sink.downs = nil
		sink.ups = nil
		data := &GarageHealthData{
			Service:   ServiceStatus{Name: "garage.service", Active: true},
			HealthAPI: HealthAPIStatus{Reachable: true, StatusCode: 200, Status: "ok"},
			Metrics:   &PrometheusMetrics{Available: true, BlockCorruptionCounter: val},
		}
		evaluateAlarms(data, cfg, sink)
		return data
	}

	d1 := run(9)
	if !d1.IsHealthy {
		t.Fatal("initial baseline seeding (9) must not mark unhealthy")
	}
	if _, ok := sink.findDown("garage_block_corruption"); ok {
		t.Fatal("initial baseline seeding must not fire alarm")
	}
	if _, ok := sink.findUp("garage_block_corruption"); !ok {
		t.Fatal("initial baseline seeding should call localUp")
	}

	d2 := run(9)
	if !d2.IsHealthy {
		t.Fatal("unchanged counter must remain healthy")
	}
	if _, ok := sink.findDown("garage_block_corruption"); ok {
		t.Fatal("unchanged counter must not fire alarm")
	}

	d3 := run(11)
	if d3.IsHealthy {
		t.Fatal("increasing counter must mark unhealthy")
	}
	c, ok := sink.findDown("garage_block_corruption")
	if !ok || !c.noInterval || !strings.Contains(c.message, "increased by 2 (prev=9, current=11)") {
		t.Fatalf("unexpected delta alarm: %+v, ok=%v", c, ok)
	}

	d4 := run(11)
	if !d4.IsHealthy {
		t.Fatal("steady counter after spike should recover")
	}
	if _, ok := sink.findUp("garage_block_corruption"); !ok {
		t.Fatal("steady counter should emit localUp")
	}

	d5 := run(0)
	if !d5.IsHealthy {
		t.Fatal("restart reset to 0 should stay healthy")
	}
	if _, ok := sink.findUp("garage_block_corruption"); !ok {
		t.Fatal("restart reset to 0 should emit localUp")
	}
	if sink.counters["counter:block_corruption"] != 0 {
		t.Fatalf("baseline should reset to 0, got %v", sink.counters["counter:block_corruption"])
	}

	sink.counters["counter:block_corruption"] = 11
	d6 := run(2)
	if d6.IsHealthy {
		t.Fatal("restart with non-zero counter (2) must alert")
	}
	if _, ok := sink.findDown("garage_block_corruption"); !ok {
		t.Fatal("restart with non-zero counter must fire alarm")
	}
}

func TestScrubPersistentErrorsDelta(t *testing.T) {
	cfg := defaultGarageConfig()
	cfg.Alarm.Enabled = boolPtr(true)
	sink := newFakeAlarmSink()

	run := func(scrubPersistent int64, workerConsec int64) *GarageHealthData {
		sink.downs = nil
		sink.ups = nil
		var errWorkers []WorkerErrorInfo
		if workerConsec > 0 {
			errWorkers = append(errWorkers, WorkerErrorInfo{
				Name:              "Table sync",
				State:             "busy",
				ConsecutiveErrors: workerConsec,
			})
		}
		data := &GarageHealthData{
			Service:   ServiceStatus{Name: "garage.service", Active: true},
			HealthAPI: HealthAPIStatus{Reachable: true, StatusCode: 200, Status: "ok"},
			Workers: &WorkerSummary{
				Total:        5,
				ErrorWorkers: errWorkers,
				Scrub:        &ScrubWorkerInfo{State: "idle", PersistentErrors: scrubPersistent},
			},
		}
		evaluateAlarms(data, cfg, sink)
		return data
	}

	d1 := run(647, 10)
	if !d1.IsHealthy {
		t.Fatal("baseline scrub=647 and retired worker consecutive errors must stay healthy")
	}
	if _, ok := sink.findDown("garage_workers"); ok {
		t.Fatal("retired garage_workers must not fire alarm")
	}
	if _, ok := sink.findDown("garage_scrub_errors"); ok {
		t.Fatal("baseline scrub=647 must not alarm garage_scrub_errors")
	}

	d2 := run(650, 0)
	if d2.IsHealthy {
		t.Fatal("scrub persistentErrors increase (647 -> 650) must alert")
	}
	c, ok := sink.findDown("garage_scrub_errors")
	if !ok || !c.noInterval || !strings.Contains(c.message, "scrub persistentErrors increased by +3 (647 -> 650)") {
		t.Fatalf("expected immediate garage_scrub_errors alarm, got %+v, ok=%v", c, ok)
	}

	d3 := run(650, 0)
	if !d3.IsHealthy {
		t.Fatal("unchanged scrub=650 should recover")
	}
	if _, ok := sink.findUp("garage_scrub_errors"); !ok {
		t.Fatal("expected garage_scrub_errors recovery")
	}
}

func TestServiceDownSuppressesHealthAndThresholds(t *testing.T) {
	cfg := defaultGarageConfig()
	cfg.Alarm.Enabled = boolPtr(true)

	t.Run("service inactive suppresses garage_health", func(t *testing.T) {
		sink := newFakeAlarmSink()
		data := &GarageHealthData{
			Service:   ServiceStatus{Name: "garage.service", Active: false},
			HealthAPI: HealthAPIStatus{Reachable: false, Status: "critical", Error: "connection refused"},
		}
		evaluateAlarms(data, cfg, sink)
		if _, ok := sink.findDown("garage_service"); !ok {
			t.Fatal("expected garage_service down alarm")
		}
		if _, ok := sink.findDown("garage_health"); ok {
			t.Fatal("garage_health must be suppressed while service is inactive")
		}
		clearedHealth := false
		for _, k := range sink.cleared {
			if k == "garage_health" {
				clearedHealth = true
				break
			}
		}
		if !clearedHealth {
			t.Fatalf("expected ClearAlarmState(garage_health), cleared=%v", sink.cleared)
		}
	})

	t.Run("health latency warning vs critical", func(t *testing.T) {
		sink := newFakeAlarmSink()
		warnData := &GarageHealthData{
			Service:   ServiceStatus{Name: "garage.service", Active: true},
			HealthAPI: HealthAPIStatus{Reachable: true, StatusCode: 200, LatencyMs: 1200, Status: "warning"},
		}
		evaluateAlarms(warnData, cfg, sink)
		if _, ok := sink.findDown("garage_health"); ok {
			t.Fatal("500-1999ms warning must not fire garage_health alarm")
		}
		if _, ok := sink.findUp("garage_health"); !ok {
			t.Fatal("warning latency should emit garage_health up")
		}

		sink.downs = nil
		critData := &GarageHealthData{
			Service:   ServiceStatus{Name: "garage.service", Active: true},
			HealthAPI: HealthAPIStatus{Reachable: true, StatusCode: 200, LatencyMs: 2500, Status: "critical"},
		}
		evaluateAlarms(critData, cfg, sink)
		if _, ok := sink.findDown("garage_health"); !ok {
			t.Fatal(">=2000ms critical latency must fire garage_health alarm")
		}
	})

	t.Run("LMDB freelist 5-14.9 MiB UI-only and >=15 MiB alarm with 1 MiB hysteresis", func(t *testing.T) {
		sink := newFakeAlarmSink()
		mid := &GarageHealthData{
			Service:   ServiceStatus{Name: "garage.service", Active: true},
			HealthAPI: HealthAPIStatus{Reachable: true, StatusCode: 200, Status: "ok"},
			LMDB:      &LMDBStats{FreelistBytes: 10 * bytesPerMiB, FreelistPages: 2560, MapSizeBytes: 1000, MapUsedBytes: 100, MapUsagePct: 10},
		}
		evaluateAlarms(mid, cfg, sink)
		if mid.LMDB.Status != "warning" {
			t.Errorf("10 MiB freelist should set UI Status=warning, got %q", mid.LMDB.Status)
		}
		if _, ok := sink.findDown("garage_lmdb_freelist"); ok {
			t.Fatal("10 MiB freelist (<15 MiB) must not fire alarm")
		}

		high := &GarageHealthData{
			Service:   ServiceStatus{Name: "garage.service", Active: true},
			HealthAPI: HealthAPIStatus{Reachable: true, StatusCode: 200, Status: "ok"},
			LMDB:      &LMDBStats{FreelistBytes: 16 * bytesPerMiB, FreelistPages: 4096, MapSizeBytes: 1000, MapUsedBytes: 100, MapUsagePct: 10},
		}
		evaluateAlarms(high, cfg, sink)
		if _, ok := sink.findDown("garage_lmdb_freelist"); !ok {
			t.Fatal("16 MiB freelist (>=15 MiB) must fire alarm")
		}

		// 14.5 MiB stays alarmed within 1 MiB hysteresis band (15 - 1 = 14 MiB).
		sink.downs = nil
		band := &GarageHealthData{
			Service:   ServiceStatus{Name: "garage.service", Active: true},
			HealthAPI: HealthAPIStatus{Reachable: true, StatusCode: 200, Status: "ok"},
			LMDB:      &LMDBStats{FreelistBytes: uint64(14.5 * bytesPerMiB), FreelistPages: 3712, MapSizeBytes: 1000, MapUsedBytes: 100, MapUsagePct: 10},
		}
		evaluateAlarms(band, cfg, sink)
		if _, ok := sink.findDown("garage_lmdb_freelist"); !ok {
			t.Fatal("14.5 MiB freelist must stay alarmed inside 1 MiB hysteresis band")
		}

		sink.downs = nil
		sink.ups = nil
		low := &GarageHealthData{
			Service:   ServiceStatus{Name: "garage.service", Active: true},
			HealthAPI: HealthAPIStatus{Reachable: true, StatusCode: 200, Status: "ok"},
			LMDB:      &LMDBStats{FreelistBytes: 13 * bytesPerMiB, FreelistPages: 3328, MapSizeBytes: 1000, MapUsedBytes: 100, MapUsagePct: 10},
		}
		evaluateAlarms(low, cfg, sink)
		if _, ok := sink.findUp("garage_lmdb_freelist"); !ok {
			t.Fatal("13 MiB freelist (<14 MiB) should clear alarm")
		}
	})
}

func TestUnifiedClusterHealthAndRetiredAlarmCleanup(t *testing.T) {
	cfg := defaultGarageConfig()
	cfg.Alarm.Enabled = boolPtr(true)
	sink := newFakeAlarmSink()
	secsAgo := int64(45)

	data := &GarageHealthData{
		Service:   ServiceStatus{Name: "garage.service", Active: true},
		HealthAPI: HealthAPIStatus{Reachable: true, StatusCode: 200, Status: "ok"},
		IsLeader:  true,
		Cluster: &ClusterStatus{
			Health: &ClusterHealthSummary{
				Status:           "degraded",
				StorageNodes:     4,
				StorageNodesUp:   3,
				Partitions:       256,
				PartitionsQuorum: 256,
				PartitionsAllOk:  192,
			},
			Nodes: []NodeSummary{
				{ID: "n1", Hostname: "pve91.ist1", IsUp: true},
				{ID: "n2", Hostname: "pve91.ank1", IsUp: false, LastSeenSecsAgo: &secsAgo},
			},
			VersionMismatch:  true,
			Versions:         []string{"v2.5.0", "v2.6.0"},
			LayoutVersion:    8,
			StagedChanges:    1,
			DrainingVersions: 1,
		},
		NodeStats: &NodeStatsSummary{ResyncQueueLen: 33000000},
	}

	evaluateAlarms(data, cfg, sink)

	chAlarm, ok := sink.findDown("garage_cluster_health")
	if !ok {
		t.Fatal("expected unified garage_cluster_health alarm")
	}
	if !strings.Contains(chAlarm.message, "pve91.ank1 (last seen 45s ago)") || !strings.Contains(chAlarm.message, "storageNodesUp=3/4") {
		t.Errorf("unified cluster alarm missing down node or health detail: %s", chAlarm.message)
	}

	clearedSet := make(map[string]bool, len(sink.cleared))
	for _, k := range sink.cleared {
		clearedSet[k] = true
	}
	for _, retired := range retiredAlarmKeys {
		if !clearedSet[retired] {
			t.Errorf("retired alarm key %q was not cleared", retired)
		}
		if _, fired := sink.findDown(retired); fired {
			t.Errorf("retired alarm key %q must not fire", retired)
		}
	}
}

func TestBlockErrorsRefDelta(t *testing.T) {
	cfg := defaultGarageConfig()
	cfg.Alarm.Enabled = boolPtr(true)
	sink := newFakeAlarmSink()

	run := func(ref int) *GarageHealthData {
		sink.downs = nil
		sink.ups = nil
		data := &GarageHealthData{
			Service:     ServiceStatus{Name: "garage.service", Active: true},
			HealthAPI:   HealthAPIStatus{Reachable: true, StatusCode: 200, Status: "ok"},
			BlockErrors: &BlockErrorSummary{Total: ref + 5, Referenced: ref, Unreferenced: 5},
		}
		evaluateAlarms(data, cfg, sink)
		return data
	}

	d1 := run(2)
	if !d1.IsHealthy {
		t.Fatal("initial baseline seeding (2) must not mark unhealthy")
	}
	if _, ok := sink.findDown("garage_block_errors_ref"); ok {
		t.Fatal("initial baseline seeding must not alarm")
	}

	d2 := run(4)
	if d2.IsHealthy {
		t.Fatal("increase (2 -> 4) must alert")
	}
	c, ok := sink.findDown("garage_block_errors_ref")
	if !ok || !c.noInterval || !strings.Contains(c.message, "+2 (prev=2, current=4)") {
		t.Fatalf("unexpected delta alarm: %+v, ok=%v", c, ok)
	}

	d3 := run(1)
	if !d3.IsHealthy {
		t.Fatal("drop (4 -> 1) should lower baseline without alarming")
	}
	if sink.counters["counter:block_errors_ref"] != 1 {
		t.Fatalf("baseline should drop to 1, got %v", sink.counters["counter:block_errors_ref"])
	}

	d4 := run(2)
	if d4.IsHealthy {
		t.Fatal("subsequent rise (1 -> 2) must alert again")
	}
	if _, ok := sink.findDown("garage_block_errors_ref"); !ok {
		t.Fatal("expected alarm after drop and subsequent rise")
	}
}

func TestFollowerLayoutUIOmitsZeroHistory(t *testing.T) {
	follower := &GarageHealthData{
		Version:     "1.0.0",
		LastChecked: "2026-12-09 15:00:00",
		IsLeader:    false,
		Service:     ServiceStatus{Name: "garage.service", Active: true},
		HealthAPI:   HealthAPIStatus{Reachable: true, StatusCode: 200, Status: "ok"},
		Cluster: &ClusterStatus{
			Health:        &ClusterHealthSummary{Status: "healthy", StorageNodes: 4, StorageNodesUp: 4, Partitions: 256, PartitionsQuorum: 256, PartitionsAllOk: 256},
			LayoutVersion: 8,
		},
	}
	out := RenderGarageHealthCLI(follower, "1.0.0")
	if strings.Contains(out, "minAck v0") {
		t.Errorf("follower layout line should not show minAck v0:\n%s", out)
	}
	if !strings.Contains(out, "v8") {
		t.Errorf("follower layout line should show v8:\n%s", out)
	}

	leader := &GarageHealthData{
		Version:     "1.0.0",
		LastChecked: "2026-12-09 15:00:00",
		IsLeader:    true,
		Service:     ServiceStatus{Name: "garage.service", Active: true},
		HealthAPI:   HealthAPIStatus{Reachable: true, StatusCode: 200, Status: "ok"},
		Cluster: &ClusterStatus{
			Health:        &ClusterHealthSummary{Status: "healthy", StorageNodes: 4, StorageNodesUp: 4, Partitions: 256, PartitionsQuorum: 256, PartitionsAllOk: 256},
			LayoutVersion: 8,
			MinAck:        8,
		},
	}
	leaderOut := RenderGarageHealthCLI(leader, "1.0.0")
	if !strings.Contains(leaderOut, "v8 (minAck v8, staged 0, draining 0)") {
		t.Errorf("leader layout line should show full layout details:\n%s", leaderOut)
	}
}
