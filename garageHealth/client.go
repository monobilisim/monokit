//go:build linux

package garageHealth

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"
)

type AdminClient struct {
	baseURL      string
	adminToken   string
	metricsToken string
	httpClient   *http.Client
}

func NewAdminClient(baseURL, adminToken, metricsToken string, timeout time.Duration) *AdminClient {
	if baseURL == "" {
		baseURL = defaultAdminURL
	}
	if timeout <= 0 {
		timeout = 10 * time.Second
	}
	return &AdminClient{
		baseURL:      strings.TrimRight(baseURL, "/"),
		adminToken:   adminToken,
		metricsToken: metricsToken,
		httpClient:   &http.Client{Timeout: timeout},
	}
}

type multiResponse[T any] struct {
	Success map[string]T      `json:"success"`
	Error   map[string]string `json:"error"`
}

func unwrapMulti[T any](body []byte) (T, error) {
	var zero T
	var mr multiResponse[T]
	if err := json.Unmarshal(body, &mr); err != nil {
		return zero, err
	}
	for _, val := range mr.Success {
		return val, nil
	}
	for node, errMsg := range mr.Error {
		return zero, fmt.Errorf("node %s: %s", node, errMsg)
	}
	return zero, fmt.Errorf("empty multi-response")
}

type NodeInfoResp struct {
	NodeID        string `json:"nodeId"`
	GarageVersion string `json:"garageVersion"`
	DBEngine      string `json:"dbEngine"`
	Hostname      string `json:"hostname"`
	IsUp          *bool  `json:"isUp"`
	Draining      *bool  `json:"draining"`
}

type ClusterHealthResp struct {
	Status           string `json:"status"`
	KnownNodes       int    `json:"knownNodes"`
	ConnectedNodes   int    `json:"connectedNodes"`
	StorageNodes     int    `json:"storageNodes"`
	StorageNodesUp   int    `json:"storageNodesUp"`
	Partitions       int    `json:"partitions"`
	PartitionsQuorum int    `json:"partitionsQuorum"`
	PartitionsAllOk  int    `json:"partitionsAllOk"`
}

type FreeSpaceResp struct {
	Available uint64 `json:"available"`
	Total     uint64 `json:"total"`
}

type NodeRoleResp struct {
	Zone     string   `json:"zone"`
	Capacity *uint64  `json:"capacity"`
	Tags     []string `json:"tags"`
}

type NodeResp struct {
	ID                string         `json:"id"`
	Hostname          string         `json:"hostname"`
	GarageVersion     string         `json:"garageVersion"`
	IsUp              bool           `json:"isUp"`
	Draining          bool           `json:"draining"`
	Role              *NodeRoleResp  `json:"role"`
	LastSeenSecsAgo   *int64         `json:"lastSeenSecsAgo"`
	ResyncQueueLen    *int64         `json:"resyncQueueLen"`
	DataPartition     *FreeSpaceResp `json:"dataPartition"`
	MetadataPartition *FreeSpaceResp `json:"metadataPartition"`
}

func (n NodeResp) isStorageNode() bool {
	return n.Role != nil && n.Role.Capacity != nil && *n.Role.Capacity > 0
}

type ClusterStatusResp struct {
	LayoutVersion int64      `json:"layoutVersion"`
	Nodes         []NodeResp `json:"nodes"`
}

type ClusterLayoutResp struct {
	Version           int64             `json:"version"`
	StagedRoleChanges []json.RawMessage `json:"stagedRoleChanges"`
}

type ClusterLayoutVersionResp struct {
	Version      int64  `json:"version"`
	Status       string `json:"status"`
	StorageNodes int64  `json:"storageNodes"`
	GatewayNodes int64  `json:"gatewayNodes"`
}

type ClusterLayoutHistoryResp struct {
	CurrentVersion int64                      `json:"currentVersion"`
	MinAck         int64                      `json:"minAck"`
	Versions       []ClusterLayoutVersionResp `json:"versions"`
}

type BucketQuotasResp struct {
	MaxSize    *uint64 `json:"maxSize"`
	MaxObjects *uint64 `json:"maxObjects"`
}

type BucketInfoResp struct {
	ID                         string           `json:"id"`
	GlobalAliases              []string         `json:"globalAliases"`
	Objects                    uint64           `json:"objects"`
	Bytes                      uint64           `json:"bytes"`
	Quotas                     BucketQuotasResp `json:"quotas"`
	UnfinishedUploads          uint64           `json:"unfinishedUploads"`
	UnfinishedMultipartUploads uint64           `json:"unfinishedMultipartUploads"`
	UnfinishedMultipartBytes   uint64           `json:"unfinishedMultipartUploadBytes"`
}

type BlockErrorResp struct {
	BlockHash      string `json:"blockHash"`
	Refcount       int64  `json:"refcount"`
	ErrorCount     int64  `json:"errorCount"`
	LastTrySecsAgo int64  `json:"lastTrySecsAgo"`
	NextTryInSecs  int64  `json:"nextTryInSecs"`
}

type BlockManagerStatsResp struct {
	RCEntries      int64 `json:"rcEntries"`
	ResyncQueueLen int64 `json:"resyncQueueLen"`
	ResyncErrors   int64 `json:"resyncErrors"`
}

type TableStatsResp struct {
	TableName      string `json:"tableName"`
	Items          int64  `json:"items"`
	MerkleItems    int64  `json:"merkleItems"`
	MerkleQueueLen int64  `json:"merkleQueueLen"`
	InsertQueueLen int64  `json:"insertQueueLen"`
	GCQueueLen     int64  `json:"gcQueueLen"`
}

type NodeStatisticsResp struct {
	Freeform          string                 `json:"freeform"`
	BlockManagerStats *BlockManagerStatsResp `json:"blockManagerStats"`
	TableStats        []TableStatsResp       `json:"tableStats"`
}

// WorkerState handles Garage v2's tagged union: either a string ("idle"/"busy"/"done") or {"throttled":{...}}.
type WorkerState struct {
	Name string
}

func (w *WorkerState) UnmarshalJSON(data []byte) error {
	var s string
	if err := json.Unmarshal(data, &s); err == nil {
		w.Name = s
		return nil
	}
	var obj map[string]json.RawMessage
	if err := json.Unmarshal(data, &obj); err == nil {
		for k := range obj {
			w.Name = k
			return nil
		}
	}
	w.Name = "unknown"
	return nil
}

type WorkerLastErrorResp struct {
	Message string `json:"message"`
	SecsAgo int64  `json:"secsAgo"`
}

type WorkerInfoResp struct {
	ID                int64                `json:"id"`
	Name              string               `json:"name"`
	State             WorkerState          `json:"state"`
	Errors            int64                `json:"errors"`
	ConsecutiveErrors int64                `json:"consecutiveErrors"`
	PersistentErrors  *int64               `json:"persistentErrors"`
	Progress          *string              `json:"progress"`
	QueueLength       *int64               `json:"queueLength"`
	LastError         *WorkerLastErrorResp `json:"lastError"`
}

func (c *AdminClient) doRequest(ctx context.Context, method, path string, body []byte, token string) ([]byte, int, error) {
	var reader io.Reader
	if body != nil {
		reader = bytes.NewReader(body)
	}
	req, err := http.NewRequestWithContext(ctx, method, c.baseURL+path, reader)
	if err != nil {
		return nil, 0, err
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	req.Header.Set("User-Agent", "MonoKit-GarageHealth/1.0.0")

	resp, err := c.httpClient.Do(req)
	if err != nil {
		return nil, 0, err
	}
	defer resp.Body.Close()

	respBody, err := io.ReadAll(resp.Body)
	if err != nil {
		return nil, resp.StatusCode, err
	}
	return respBody, resp.StatusCode, nil
}

func (c *AdminClient) CheckHealth(ctx context.Context) (int, time.Duration, error) {
	start := time.Now()
	_, statusCode, err := c.doRequest(ctx, http.MethodGet, "/health", nil, "")
	return statusCode, time.Since(start), err
}

func (c *AdminClient) getAdminJSON(ctx context.Context, path string, dst any) error {
	body, status, err := c.doRequest(ctx, http.MethodGet, path, nil, c.adminToken)
	if err != nil {
		return err
	}
	if status != http.StatusOK {
		return fmt.Errorf("%s returned HTTP %d: %s", path, status, strings.TrimSpace(string(body)))
	}
	return json.Unmarshal(body, dst)
}

func (c *AdminClient) GetNodeInfo(ctx context.Context) (*NodeInfoResp, error) {
	body, status, err := c.doRequest(ctx, http.MethodGet, "/v2/GetNodeInfo?node=self", nil, c.adminToken)
	if err != nil {
		return nil, err
	}
	if status != http.StatusOK {
		return nil, fmt.Errorf("/v2/GetNodeInfo returned HTTP %d: %s", status, strings.TrimSpace(string(body)))
	}
	info, err := unwrapMulti[NodeInfoResp](body)
	if err != nil {
		return nil, err
	}
	return &info, nil
}

func (c *AdminClient) GetClusterHealth(ctx context.Context) (*ClusterHealthResp, error) {
	var resp ClusterHealthResp
	if err := c.getAdminJSON(ctx, "/v2/GetClusterHealth", &resp); err != nil {
		return nil, err
	}
	return &resp, nil
}

func (c *AdminClient) GetClusterStatus(ctx context.Context) (*ClusterStatusResp, error) {
	var resp ClusterStatusResp
	if err := c.getAdminJSON(ctx, "/v2/GetClusterStatus", &resp); err != nil {
		return nil, err
	}
	return &resp, nil
}

func (c *AdminClient) GetClusterLayout(ctx context.Context) (*ClusterLayoutResp, error) {
	var resp ClusterLayoutResp
	if err := c.getAdminJSON(ctx, "/v2/GetClusterLayout", &resp); err != nil {
		return nil, err
	}
	return &resp, nil
}

func (c *AdminClient) GetClusterLayoutHistory(ctx context.Context) (*ClusterLayoutHistoryResp, error) {
	var resp ClusterLayoutHistoryResp
	if err := c.getAdminJSON(ctx, "/v2/GetClusterLayoutHistory", &resp); err != nil {
		return nil, err
	}
	return &resp, nil
}

func (c *AdminClient) ListBucketsInfo(ctx context.Context) ([]BucketInfoResp, error) {
	var resp []BucketInfoResp
	if err := c.getAdminJSON(ctx, "/v2/ListBucketsInfo", &resp); err != nil {
		return nil, err
	}
	return resp, nil
}

func (c *AdminClient) ListBlockErrors(ctx context.Context) ([]BlockErrorResp, error) {
	body, status, err := c.doRequest(ctx, http.MethodGet, "/v2/ListBlockErrors?node=self", nil, c.adminToken)
	if err != nil {
		return nil, err
	}
	if status != http.StatusOK {
		return nil, fmt.Errorf("/v2/ListBlockErrors returned HTTP %d: %s", status, strings.TrimSpace(string(body)))
	}
	return unwrapMulti[[]BlockErrorResp](body)
}

func (c *AdminClient) GetNodeStatistics(ctx context.Context) (*NodeStatisticsResp, error) {
	body, status, err := c.doRequest(ctx, http.MethodGet, "/v2/GetNodeStatistics?node=self", nil, c.adminToken)
	if err != nil {
		return nil, err
	}
	if status != http.StatusOK {
		return nil, fmt.Errorf("/v2/GetNodeStatistics returned HTTP %d: %s", status, strings.TrimSpace(string(body)))
	}
	stats, err := unwrapMulti[NodeStatisticsResp](body)
	if err != nil {
		return nil, err
	}
	return &stats, nil
}

func (c *AdminClient) ListWorkers(ctx context.Context) ([]WorkerInfoResp, error) {
	payload := []byte(`{"busyOnly":false,"errorOnly":false}`)
	body, status, err := c.doRequest(ctx, http.MethodPost, "/v2/ListWorkers?node=self", payload, c.adminToken)
	if err != nil {
		return nil, err
	}
	if status != http.StatusOK {
		return nil, fmt.Errorf("/v2/ListWorkers returned HTTP %d: %s", status, strings.TrimSpace(string(body)))
	}
	return unwrapMulti[[]WorkerInfoResp](body)
}
