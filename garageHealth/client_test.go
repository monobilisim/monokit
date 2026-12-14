//go:build linux

package garageHealth

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

func TestAdminClientEndpointsAndAuth(t *testing.T) {
	const adminTok = "adm-secret"
	const metricsTok = "met-secret"

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/health":
			w.WriteHeader(http.StatusOK)
			return
		case "/metrics":
			if r.Header.Get("Authorization") != "Bearer "+metricsTok {
				w.WriteHeader(http.StatusForbidden)
				return
			}
			w.Write([]byte("# HELP block_corruption_counter corrupted blocks\nblock_corruption_counter 2\nblock_ram_buffer_free_kb 65536\n"))
			return
		}

		if r.Header.Get("Authorization") != "Bearer "+adminTok {
			w.WriteHeader(http.StatusForbidden)
			return
		}

		switch r.URL.Path {
		case "/v2/GetNodeInfo":
			w.Write([]byte(`{"success":{"node-a":{"nodeId":"node-a","garageVersion":"v2.6.0","dbEngine":"lmdb","hostname":"pve91.ist1"}},"error":{}}`))
		case "/v2/GetClusterHealth":
			w.Write([]byte(`{"status":"healthy","knownNodes":4,"connectedNodes":4,"storageNodes":4,"storageNodesUp":4,"partitions":256,"partitionsQuorum":256,"partitionsAllOk":256}`))
		case "/v2/GetClusterStatus":
			w.Write([]byte(`{"layoutVersion":12,"nodes":[` +
				`{"id":"node-b","hostname":"pve91.ist2","garageVersion":"v2.6.0","isUp":true,"draining":false,"role":null},` +
				`{"id":"node-a","hostname":"pve91.ist1","garageVersion":"v2.6.0","isUp":true,"draining":false,"role":{"zone":"ist1","capacity":120000000000000,"tags":["nvme"]}},` +
				`{"id":"node-g","hostname":"gw.ist1","garageVersion":"v2.6.0","isUp":true,"draining":false,"role":{"zone":"ist1","capacity":null,"tags":["gw"]}}` +
				`]}`))
		case "/v2/GetClusterLayout":
			w.Write([]byte(`{"version":12,"stagedRoleChanges":[]}`))
		case "/v2/GetClusterLayoutHistory":
			w.Write([]byte(`{"currentVersion":12,"minAck":12,"versions":[{"version":12,"status":"Current","storageNodes":4,"gatewayNodes":0}]}`))
		case "/v2/ListBucketsInfo":
			w.Write([]byte(`[{"id":"b1","globalAliases":["app-backups"],"objects":100,"bytes":850,"quotas":{"maxSize":1000,"maxObjects":500},"unfinishedUploads":1,"unfinishedMultipartUploads":1,"unfinishedMultipartUploadBytes":1024}]`))
		case "/v2/ListBlockErrors":
			w.Write([]byte(`{"success":{"node-a":[{"blockHash":"abc","refcount":0,"errorCount":3,"lastTrySecsAgo":10,"nextTryInSecs":60},{"blockHash":"def","refcount":2,"errorCount":5,"lastTrySecsAgo":5,"nextTryInSecs":30}]},"error":{}}`))
		case "/v2/GetNodeStatistics":
			w.Write([]byte(`{"success":{"node-a":{"freeform":"ok","blockManagerStats":{"rcEntries":100,"resyncQueueLen":25,"resyncErrors":1},"tableStats":[{"tableName":"block_ref","items":10,"merkleItems":10,"merkleQueueLen":2,"insertQueueLen":3,"gcQueueLen":4}]}},"error":{}}`))
		case "/v2/ListWorkers":
			if r.Method != http.MethodPost {
				w.WriteHeader(http.StatusMethodNotAllowed)
				return
			}
			w.Write([]byte(`{"success":{"node-a":[{"id":1,"name":"Block scrub worker","state":{"throttled":{"durationSecs":1.5}},"errors":0,"consecutiveErrors":0,"persistentErrors":0,"progress":"42%"},{"id":2,"name":"Table sync","state":"busy","errors":2,"consecutiveErrors":1,"lastError":{"message":"timeout","secsAgo":12}}]},"error":{}}`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	client := NewAdminClient(srv.URL, adminTok, metricsTok, 5*time.Second)
	ctx := context.Background()

	code, _, err := client.CheckHealth(ctx)
	if err != nil || code != 200 {
		t.Fatalf("CheckHealth = %d, %v", code, err)
	}

	ni, err := client.GetNodeInfo(ctx)
	if err != nil || ni.NodeID != "node-a" || ni.DBEngine != "lmdb" {
		t.Fatalf("GetNodeInfo = %+v, %v", ni, err)
	}

	ch, err := client.GetClusterHealth(ctx)
	if err != nil || ch.Status != "healthy" || ch.PartitionsQuorum != 256 {
		t.Fatalf("GetClusterHealth = %+v, %v", ch, err)
	}

	cs, err := client.GetClusterStatus(ctx)
	if err != nil || len(cs.Nodes) != 3 {
		t.Fatalf("GetClusterStatus = %+v, %v", cs, err)
	}
	if cs.Nodes[0].Role != nil || cs.Nodes[0].isStorageNode() {
		t.Errorf("node-b expected role=nil non-storage, got %+v", cs.Nodes[0].Role)
	}
	if cs.Nodes[1].Role == nil || cs.Nodes[1].Role.Zone != "ist1" || cs.Nodes[1].Role.Capacity == nil || *cs.Nodes[1].Role.Capacity != 120000000000000 || !cs.Nodes[1].isStorageNode() {
		t.Errorf("node-a expected storage role, got %+v", cs.Nodes[1].Role)
	}
	if cs.Nodes[2].Role == nil || cs.Nodes[2].Role.Capacity != nil || cs.Nodes[2].isStorageNode() {
		t.Errorf("node-g expected gateway role (capacity=nil, non-storage), got %+v", cs.Nodes[2].Role)
	}

	cl, err := client.GetClusterLayout(ctx)
	if err != nil || cl.Version != 12 {
		t.Fatalf("GetClusterLayout = %+v, %v", cl, err)
	}

	clh, err := client.GetClusterLayoutHistory(ctx)
	if err != nil || clh.MinAck != 12 {
		t.Fatalf("GetClusterLayoutHistory = %+v, %v", clh, err)
	}

	buckets, err := client.ListBucketsInfo(ctx)
	if err != nil || len(buckets) != 1 || buckets[0].GlobalAliases[0] != "app-backups" {
		t.Fatalf("ListBucketsInfo = %+v, %v", buckets, err)
	}

	berrs, err := client.ListBlockErrors(ctx)
	if err != nil || len(berrs) != 2 || berrs[1].Refcount != 2 {
		t.Fatalf("ListBlockErrors = %+v, %v", berrs, err)
	}

	ns, err := client.GetNodeStatistics(ctx)
	if err != nil || ns.BlockManagerStats.ResyncQueueLen != 25 || len(ns.TableStats) != 1 {
		t.Fatalf("GetNodeStatistics = %+v, %v", ns, err)
	}

	workers, err := client.ListWorkers(ctx)
	if err != nil || len(workers) != 2 {
		t.Fatalf("ListWorkers = %+v, %v", workers, err)
	}
	if workers[0].State.Name != "throttled" || workers[1].State.Name != "busy" {
		t.Errorf("worker states = %q, %q; want throttled, busy", workers[0].State.Name, workers[1].State.Name)
	}

	metrics, err := client.FetchMetrics(ctx)
	if err != nil || !metrics.Available || metrics.BlockCorruptionCounter != 2 || metrics.BlockRAMBufferFreeKB != 65536 {
		t.Fatalf("FetchMetrics = %+v, %v", metrics, err)
	}

	badMetricsClient := NewAdminClient(srv.URL, adminTok, "wrong-token", 5*time.Second)
	skipped, err := badMetricsClient.FetchMetrics(ctx)
	if err != nil || skipped.Available {
		t.Fatalf("expected silent skip on 403 /metrics, got %+v, err=%v", skipped, err)
	}
}
