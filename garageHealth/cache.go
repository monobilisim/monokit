//go:build linux

package garageHealth

import (
	"encoding/json"
	"time"

	"github.com/monobilisim/monokit/common/healthdb"
)

const (
	cacheKeyAPI     = "cache:api"
	cacheKeyBuckets = "cache:buckets"
)

type CacheStore interface {
	Get(key string) (payload string, cachedAt time.Time, nextCheckAt *time.Time, found bool, err error)
	Put(key string, payload string, nextCheckAt *time.Time, cachedAt time.Time) error
}

type healthDBCacheStore struct{}

func (healthDBCacheStore) Get(key string) (string, time.Time, *time.Time, bool, error) {
	return healthdb.GetJSON(healthDBModule, key)
}

func (healthDBCacheStore) Put(key string, payload string, nextCheckAt *time.Time, cachedAt time.Time) error {
	return healthdb.PutJSON(healthDBModule, key, payload, nextCheckAt, cachedAt)
}

type apiCachePayload struct {
	NodeID        string             `json:"node_id,omitempty"`
	GarageVersion string             `json:"garage_version,omitempty"`
	DBEngine      string             `json:"db_engine,omitempty"`
	IsLeader      bool               `json:"is_leader"`
	IsStandalone  bool               `json:"is_standalone,omitempty"`
	LeaderNodeID  string             `json:"leader_node_id,omitempty"`
	Unhealthy     bool               `json:"unhealthy,omitempty"`
	Cluster       *ClusterStatus     `json:"cluster,omitempty"`
	BlockErrors   *BlockErrorSummary `json:"block_errors,omitempty"`
	Workers       *WorkerSummary     `json:"workers,omitempty"`
	NodeStats     *NodeStatsSummary  `json:"node_stats,omitempty"`
	Metrics       *PrometheusMetrics `json:"metrics,omitempty"`
}

type bucketsCachePayload struct {
	Buckets   []BucketSummary `json:"buckets,omitempty"`
	Unhealthy bool            `json:"unhealthy,omitempty"`
}

func loadCachedJSON[T any](store CacheStore, key string, now time.Time, ignoreExpiry bool) (*T, time.Time, bool) {
	if store == nil {
		return nil, time.Time{}, false
	}
	raw, cachedAt, nextCheckAt, found, err := store.Get(key)
	if err != nil || !found || raw == "" {
		return nil, time.Time{}, false
	}
	if !ignoreExpiry {
		if nextCheckAt == nil || !now.Before(*nextCheckAt) {
			return nil, time.Time{}, false
		}
	}
	var out T
	if err := json.Unmarshal([]byte(raw), &out); err != nil {
		return nil, time.Time{}, false
	}
	return &out, cachedAt, true
}

func saveCachedJSON(store CacheStore, key string, v any, now time.Time, intervalMinutes int) {
	if store == nil {
		return
	}
	b, err := json.Marshal(v)
	if err != nil {
		return
	}
	var next *time.Time
	if intervalMinutes > 0 {
		t := now.Add(time.Duration(intervalMinutes) * time.Minute)
		next = &t
	}
	_ = store.Put(key, string(b), next, now)
}
