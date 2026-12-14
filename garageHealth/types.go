//go:build linux

package garageHealth

import "time"

type GarageHealthProvider struct{}

func (p *GarageHealthProvider) Name() string {
	return "garageHealth"
}

func (p *GarageHealthProvider) Collect(hostname string) (interface{}, error) {
	cfg := loadGarageConfigOrDefault()
	return CollectGarageHealthData(cfg, hostname), nil
}

type GarageConfig struct {
	Garage GarageSection `mapstructure:"garage" yaml:"garage"`
	Alarm  AlarmSection  `mapstructure:"alarm" yaml:"alarm"`
}

type GarageSection struct {
	ConfigPath                 string            `mapstructure:"config_path" yaml:"config_path"`
	AdminURL                   string            `mapstructure:"admin_url" yaml:"admin_url"`
	AdminToken                 string            `mapstructure:"admin_token" yaml:"admin_token"`
	MetricsToken               string            `mapstructure:"metrics_token" yaml:"metrics_token"`
	ServiceName                string            `mapstructure:"service_name" yaml:"service_name"`
	TimeoutSeconds             int               `mapstructure:"timeout_seconds" yaml:"timeout_seconds"`
	ClusterName                string            `mapstructure:"cluster_name" yaml:"cluster_name"`
	ClusterRole                string            `mapstructure:"cluster_role" yaml:"cluster_role"`
	APICheckIntervalMinutes    *int              `mapstructure:"api_check_interval_minutes" yaml:"api_check_interval_minutes"`
	BucketCheckIntervalMinutes *int              `mapstructure:"bucket_check_interval_minutes" yaml:"bucket_check_interval_minutes"`
	Thresholds                 ThresholdsSection `mapstructure:"thresholds" yaml:"thresholds"`
	BucketIgnore               []string          `mapstructure:"bucket_ignore" yaml:"bucket_ignore"`
}

type ThresholdsSection struct {
	HealthWarnMs                int     `mapstructure:"health_warn_ms" yaml:"health_warn_ms"`
	HealthCritMs                int     `mapstructure:"health_crit_ms" yaml:"health_crit_ms"`
	LMDBFreelistWarnMB          float64 `mapstructure:"lmdb_freelist_warn_mb" yaml:"lmdb_freelist_warn_mb"`
	LMDBFreelistCritMB          float64 `mapstructure:"lmdb_freelist_crit_mb" yaml:"lmdb_freelist_crit_mb"`
	LMDBMapWarnPct              float64 `mapstructure:"lmdb_map_warn_pct" yaml:"lmdb_map_warn_pct"`
	LMDBMapCritPct              float64 `mapstructure:"lmdb_map_crit_pct" yaml:"lmdb_map_crit_pct"`
	MetadataDiskWarnPct         float64 `mapstructure:"metadata_disk_warn_pct" yaml:"metadata_disk_warn_pct"`
	MetadataDiskCritPct         float64 `mapstructure:"metadata_disk_crit_pct" yaml:"metadata_disk_crit_pct"`
	DataDiskWarnPct             float64 `mapstructure:"data_disk_warn_pct" yaml:"data_disk_warn_pct"`
	DataDiskCritPct             float64 `mapstructure:"data_disk_crit_pct" yaml:"data_disk_crit_pct"`
	BucketSizeWarnPct           float64 `mapstructure:"bucket_size_warn_pct" yaml:"bucket_size_warn_pct"`
	BucketSizeCritPct           float64 `mapstructure:"bucket_size_crit_pct" yaml:"bucket_size_crit_pct"`
	BucketObjectsWarnPct        float64 `mapstructure:"bucket_objects_warn_pct" yaml:"bucket_objects_warn_pct"`
	BucketObjectsCritPct        float64 `mapstructure:"bucket_objects_crit_pct" yaml:"bucket_objects_crit_pct"`
	UnfinishedMultipartWarnGB   float64 `mapstructure:"unfinished_multipart_warn_gb" yaml:"unfinished_multipart_warn_gb"`
	BlockErrorsUnrefWarn        int     `mapstructure:"block_errors_unreferenced_warn" yaml:"block_errors_unreferenced_warn"`
	RPCConnWarn                 int     `mapstructure:"rpc_conn_warn" yaml:"rpc_conn_warn"`
	ResyncQueueWarn             int64   `mapstructure:"resync_queue_warn" yaml:"resync_queue_warn"`
	WorkerConsecutiveErrorsWarn int64   `mapstructure:"worker_consecutive_errors_warn" yaml:"worker_consecutive_errors_warn"`
	CounterDigestMinutes        int     `mapstructure:"counter_digest_minutes" yaml:"counter_digest_minutes"`
	CounterQuietRecoveryMinutes int     `mapstructure:"counter_quiet_recovery_minutes" yaml:"counter_quiet_recovery_minutes"`
	CounterBurstCrit            int64   `mapstructure:"counter_burst_crit" yaml:"counter_burst_crit"`
}

type AlarmSection struct {
	Enabled    *bool    `mapstructure:"enabled" yaml:"enabled"`
	Interval   *float64 `mapstructure:"interval" yaml:"interval"`
	UpInterval *float64 `mapstructure:"up_interval" yaml:"up_interval"`
}

type GarageHealthData struct {
	Version         string             `json:"version"`
	LastChecked     string             `json:"last_checked"`
	checkedAt       time.Time          `json:"-"`
	Hostname        string             `json:"hostname"`
	NodeID          string             `json:"node_id,omitempty"`
	GarageVersion   string             `json:"garage_version,omitempty"`
	DBEngine        string             `json:"db_engine,omitempty"`
	ConfigPath      string             `json:"config_path,omitempty"`
	AdminURL        string             `json:"admin_url,omitempty"`
	AdminAPIError   string             `json:"admin_api_error,omitempty"`
	ClusterName     string             `json:"cluster_name"`
	ClusterRole     string             `json:"cluster_role"`
	IsLeader        bool               `json:"is_leader"`
	IsStandalone    bool               `json:"is_standalone,omitempty"`
	LeaderNodeID    string             `json:"leader_node_id,omitempty"`
	APIBackpressure bool               `json:"api_backpressure,omitempty"`
	APICached       bool               `json:"api_cached,omitempty"`
	APICachedAt     *time.Time         `json:"api_cached_at,omitempty"`
	BucketsCached   bool               `json:"buckets_cached,omitempty"`
	BucketsCachedAt *time.Time         `json:"buckets_cached_at,omitempty"`
	Service         ServiceStatus      `json:"service"`
	HealthAPI       HealthAPIStatus    `json:"health_api"`
	LMDB            *LMDBStats         `json:"lmdb,omitempty"`
	Disks           []DiskStatus       `json:"disks,omitempty"`
	RPCConn         RPCConnStatus      `json:"rpc_conn"`
	Cluster         *ClusterStatus     `json:"cluster,omitempty"`
	Buckets         []BucketSummary    `json:"buckets,omitempty"`
	BlockErrors     *BlockErrorSummary `json:"block_errors,omitempty"`
	Workers         *WorkerSummary     `json:"workers,omitempty"`
	NodeStats       *NodeStatsSummary  `json:"node_stats,omitempty"`
	Metrics         *PrometheusMetrics `json:"metrics,omitempty"`
	IsHealthy       bool               `json:"is_healthy"`
}

type ServiceStatus struct {
	Name   string `json:"name"`
	Active bool   `json:"active"`
}

type HealthAPIStatus struct {
	Reachable  bool    `json:"reachable"`
	StatusCode int     `json:"status_code"`
	LatencyMs  float64 `json:"latency_ms"`
	Status     string  `json:"status"`
	Error      string  `json:"error,omitempty"`
}

type LMDBStats struct {
	DataPath        string  `json:"data_path"`
	PageSize        uint32  `json:"page_size"`
	MetaVersion     uint32  `json:"meta_version"`
	MapSizeBytes    uint64  `json:"map_size_bytes"`
	MapUsedBytes    uint64  `json:"map_used_bytes"`
	MapUsagePct     float64 `json:"map_usage_pct"`
	FreelistPages   uint64  `json:"freelist_pages"`
	FreelistBytes   uint64  `json:"freelist_bytes"`
	FreelistEntries uint64  `json:"freelist_entries"`
	FileSizeBytes   uint64  `json:"file_size_bytes"`
	TxnID           uint64  `json:"txn_id"`
	Status          string  `json:"status"`
	Error           string  `json:"error,omitempty"`
}

type DiskStatus struct {
	Role       string  `json:"role"`
	Path       string  `json:"path"`
	TotalBytes uint64  `json:"total_bytes"`
	AvailBytes uint64  `json:"avail_bytes"`
	UsedBytes  uint64  `json:"used_bytes"`
	UsedPct    float64 `json:"used_pct"`
	Accessible bool    `json:"accessible"`
	Status     string  `json:"status"`
	Error      string  `json:"error,omitempty"`
}

type RPCConnStatus struct {
	Port          int    `json:"port"`
	Established   int    `json:"established"`
	WarnThreshold int    `json:"warn_threshold"`
	Exceeded      bool   `json:"exceeded"`
	Error         string `json:"error,omitempty"`
}

type ClusterStatus struct {
	Health           *ClusterHealthSummary `json:"health,omitempty"`
	Nodes            []NodeSummary         `json:"nodes,omitempty"`
	VersionMismatch  bool                  `json:"version_mismatch"`
	Versions         []string              `json:"versions,omitempty"`
	StagedChanges    int                   `json:"staged_changes"`
	LayoutVersion    int64                 `json:"layout_version"`
	MinAck           int64                 `json:"min_ack"`
	DrainingVersions int                   `json:"draining_versions"`
	Error            string                `json:"error,omitempty"`
}

type ClusterHealthSummary struct {
	Status           string `json:"status"`
	KnownNodes       int    `json:"known_nodes"`
	ConnectedNodes   int    `json:"connected_nodes"`
	StorageNodes     int    `json:"storage_nodes"`
	StorageNodesUp   int    `json:"storage_nodes_up"`
	Partitions       int    `json:"partitions"`
	PartitionsQuorum int    `json:"partitions_quorum"`
	PartitionsAllOk  int    `json:"partitions_all_ok"`
}

type NodeRoleSummary struct {
	Zone     string   `json:"zone,omitempty"`
	Capacity *uint64  `json:"capacity,omitempty"`
	Tags     []string `json:"tags,omitempty"`
}

type NodeSummary struct {
	ID              string           `json:"id"`
	Hostname        string           `json:"hostname"`
	GarageVersion   string           `json:"garage_version"`
	IsUp            bool             `json:"is_up"`
	Draining        bool             `json:"draining"`
	Role            *NodeRoleSummary `json:"role,omitempty"`
	IsStorage       bool             `json:"is_storage,omitempty"`
	LastSeenSecsAgo *int64           `json:"last_seen_secs_ago,omitempty"`
	ResyncQueueLen  *int64           `json:"resync_queue_len,omitempty"`
	DataUsedPct     *float64         `json:"data_used_pct,omitempty"`
	MetaUsedPct     *float64         `json:"meta_used_pct,omitempty"`
}

type BucketSummary struct {
	ID                         string   `json:"id"`
	Name                       string   `json:"name"`
	Aliases                    []string `json:"aliases,omitempty"`
	Objects                    uint64   `json:"objects"`
	Bytes                      uint64   `json:"bytes"`
	MaxSize                    *uint64  `json:"max_size,omitempty"`
	MaxObjects                 *uint64  `json:"max_objects,omitempty"`
	SizePct                    float64  `json:"size_pct"`
	ObjectsPct                 float64  `json:"objects_pct"`
	UnfinishedUploads          uint64   `json:"unfinished_uploads"`
	UnfinishedMultipartUploads uint64   `json:"unfinished_multipart_uploads"`
	UnfinishedMultipartBytes   uint64   `json:"unfinished_multipart_bytes"`
	Ignored                    bool     `json:"ignored"`
	Severity                   string   `json:"severity,omitempty"`
	SizeExceeded               bool     `json:"size_exceeded"`
	ObjectsExceeded            bool     `json:"objects_exceeded"`
	MultipartExceeded          bool     `json:"multipart_exceeded"`
}

type BlockErrorSummary struct {
	Total        int    `json:"total"`
	Referenced   int    `json:"referenced"`
	Unreferenced int    `json:"unreferenced"`
	Error        string `json:"error,omitempty"`
}

type WorkerSummary struct {
	Total        int               `json:"total"`
	Busy         int               `json:"busy"`
	ErrorWorkers []WorkerErrorInfo `json:"error_workers,omitempty"`
	Scrub        *ScrubWorkerInfo  `json:"scrub,omitempty"`
	Error        string            `json:"error,omitempty"`
}

type WorkerErrorInfo struct {
	Name              string `json:"name"`
	State             string `json:"state"`
	ConsecutiveErrors int64  `json:"consecutive_errors"`
	PersistentErrors  int64  `json:"persistent_errors"`
	LastError         string `json:"last_error,omitempty"`
}

type ScrubWorkerInfo struct {
	State            string `json:"state"`
	Progress         string `json:"progress,omitempty"`
	PersistentErrors int64  `json:"persistent_errors"`
}

type NodeStatsSummary struct {
	RCEntries      int64  `json:"rc_entries"`
	ResyncQueueLen int64  `json:"resync_queue_len"`
	ResyncErrors   int64  `json:"resync_errors"`
	MerkleQueueLen int64  `json:"merkle_queue_len"`
	InsertQueueLen int64  `json:"insert_queue_len"`
	GCQueueLen     int64  `json:"gc_queue_len"`
	Error          string `json:"error,omitempty"`
}

type PrometheusMetrics struct {
	Available              bool    `json:"available"`
	BlockCorruptionCounter float64 `json:"block_corruption_counter"`
	BlockRAMBufferFreeKB   float64 `json:"block_ram_buffer_free_kb"`
	HasRAMBufferMetric     bool    `json:"has_ram_buffer_metric"`
	Error                  string  `json:"error,omitempty"`
}
