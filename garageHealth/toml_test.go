//go:build linux

package garageHealth

import (
	"os"
	"path/filepath"
	"reflect"
	"testing"
)

func TestParseGarageTomlArrayDataDirAndTokenFiles(t *testing.T) {
	dir := t.TempDir()
	adminTokFile := filepath.Join(dir, "admin.token")
	metricsTokFile := filepath.Join(dir, "metrics.token")
	if err := os.WriteFile(adminTokFile, []byte("secret-admin-tok\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(metricsTokFile, []byte("secret-metrics-tok\n"), 0600); err != nil {
		t.Fatal(err)
	}

	tomlContent := `
db_engine = "lmdb"
metadata_dir = "/var/lib/garage/meta"
rpc_bind_addr = "[::]:3901"

data_dir = [
  { path = "/mnt/garage/disk1", capacity = "20T" },
  { path = "/mnt/garage/disk2", capacity = "20T" },
]

[admin]
api_bind_addr = "0.0.0.0:3903"
admin_token_file = "` + adminTokFile + `"
metrics_token_file = "` + metricsTokFile + `"
`
	cfgPath := filepath.Join(dir, "config.toml")
	if err := os.WriteFile(cfgPath, []byte(tomlContent), 0600); err != nil {
		t.Fatal(err)
	}

	cfg, err := ParseGarageToml(cfgPath)
	if err != nil {
		t.Fatalf("ParseGarageToml failed: %v", err)
	}

	if cfg.DBEngine != "lmdb" {
		t.Errorf("DBEngine = %q, want lmdb", cfg.DBEngine)
	}
	if cfg.MetadataDir != "/var/lib/garage/meta" {
		t.Errorf("MetadataDir = %q", cfg.MetadataDir)
	}
	wantDirs := []string{"/mnt/garage/disk1", "/mnt/garage/disk2"}
	if !reflect.DeepEqual(cfg.DataDirs, wantDirs) {
		t.Errorf("DataDirs = %v, want %v", cfg.DataDirs, wantDirs)
	}
	if cfg.RPCPort != 3901 {
		t.Errorf("RPCPort = %d, want 3901", cfg.RPCPort)
	}
	if cfg.AdminURL != "http://127.0.0.1:3903" {
		t.Errorf("AdminURL = %q, want http://127.0.0.1:3903", cfg.AdminURL)
	}
	if cfg.AdminToken != "secret-admin-tok" {
		t.Errorf("AdminToken = %q, want secret-admin-tok", cfg.AdminToken)
	}
	if cfg.MetricsToken != "secret-metrics-tok" {
		t.Errorf("MetricsToken = %q, want secret-metrics-tok", cfg.MetricsToken)
	}
}

func TestParseGarageTomlStringDataDirAndEnvFallback(t *testing.T) {
	t.Setenv("GARAGE_ADMIN_TOKEN", "env-admin-token")
	t.Setenv("GARAGE_METRICS_TOKEN", "env-metrics-token")

	tomlContent := `
db_engine = "sqlite"
metadata_dir = "/srv/garage/meta"
data_dir = "/srv/garage/data"
rpc_bind_addr = "10.0.0.5:4901"

[admin]
api_bind_addr = "[::]:4903"
`
	cfg, err := ParseGarageTomlBytes([]byte(tomlContent))
	if err != nil {
		t.Fatalf("ParseGarageTomlBytes failed: %v", err)
	}

	if cfg.DBEngine != "sqlite" {
		t.Errorf("DBEngine = %q, want sqlite", cfg.DBEngine)
	}
	if !reflect.DeepEqual(cfg.DataDirs, []string{"/srv/garage/data"}) {
		t.Errorf("DataDirs = %v", cfg.DataDirs)
	}
	if cfg.RPCPort != 4901 {
		t.Errorf("RPCPort = %d, want 4901", cfg.RPCPort)
	}
	if cfg.AdminURL != "http://127.0.0.1:4903" {
		t.Errorf("AdminURL = %q, want http://127.0.0.1:4903", cfg.AdminURL)
	}
	if cfg.AdminToken != "env-admin-token" {
		t.Errorf("AdminToken = %q, want env-admin-token", cfg.AdminToken)
	}
	if cfg.MetricsToken != "env-metrics-token" {
		t.Errorf("MetricsToken = %q, want env-metrics-token", cfg.MetricsToken)
	}
}

func TestLoadGarageConfigEnvExpansionAndDefaults(t *testing.T) {
	t.Setenv("TEST_GARAGE_TOK", "expanded-secret")
	dir := t.TempDir()
	yml := `
garage:
  admin_token: "${TEST_GARAGE_TOK}"
  cluster_name: "prod-garage"
  cluster_role: "leader"
  api_check_interval_minutes: 0
  thresholds:
    lmdb_freelist_warn_mb: 8
    lmdb_freelist_crit_mb: 20
  bucket_ignore:
    - "scratch-bucket"
alarm:
  enabled: false
  interval: 5
`
	if err := os.WriteFile(filepath.Join(dir, "garage.yaml"), []byte(yml), 0600); err != nil {
		t.Fatal(err)
	}

	cfg, err := loadGarageConfigFrom(dir)
	if err != nil {
		t.Fatalf("loadGarageConfigFrom failed: %v", err)
	}
	if cfg.Garage.AdminToken != "expanded-secret" {
		t.Errorf("AdminToken = %q, want expanded-secret", cfg.Garage.AdminToken)
	}
	if cfg.Garage.ClusterName != "prod-garage" {
		t.Errorf("ClusterName = %q", cfg.Garage.ClusterName)
	}
	if cfg.Garage.ClusterRole != "leader" {
		t.Errorf("ClusterRole = %q", cfg.Garage.ClusterRole)
	}
	if apiCheckInterval(cfg) != 0 {
		t.Errorf("apiCheckInterval = %d, want explicit 0", apiCheckInterval(cfg))
	}
	if bucketCheckInterval(cfg) != 15 {
		t.Errorf("bucketCheckInterval = %d, want default 15", bucketCheckInterval(cfg))
	}
	if cfg.Garage.Thresholds.LMDBFreelistWarnMB != 8 || cfg.Garage.Thresholds.LMDBFreelistCritMB != 20 {
		t.Errorf("unexpected freelist thresholds: %+v", cfg.Garage.Thresholds)
	}
	if cfg.Garage.Thresholds.DataDiskCritPct != 95 {
		t.Errorf("default DataDiskCritPct not preserved: %v", cfg.Garage.Thresholds.DataDiskCritPct)
	}
	if cfg.Garage.TimeoutSeconds != 15 {
		t.Errorf("default TimeoutSeconds = %d, want 15", cfg.Garage.TimeoutSeconds)
	}
	if cfg.Garage.Thresholds.LMDBMapWarnPct != 85 {
		t.Errorf("default LMDBMapWarnPct = %v, want 85", cfg.Garage.Thresholds.LMDBMapWarnPct)
	}
	if cfg.Garage.Thresholds.BucketSizeWarnPct != 90 || cfg.Garage.Thresholds.BucketSizeCritPct != 95 || cfg.Garage.Thresholds.BucketObjectsWarnPct != 90 || cfg.Garage.Thresholds.BucketObjectsCritPct != 95 {
		t.Errorf("unexpected default bucket thresholds: %+v", cfg.Garage.Thresholds)
	}
	if cfg.Garage.Thresholds.RPCConnWarn != 1000 || cfg.Garage.Thresholds.BlockErrorsUnrefWarn != 10000 || cfg.Garage.Thresholds.ResyncQueueWarn != 0 || cfg.Garage.Thresholds.WorkerConsecutiveErrorsWarn != 5 {
		t.Errorf("unexpected prod threshold defaults: %+v", cfg.Garage.Thresholds)
	}
	if cfg.Garage.Thresholds.CounterDigestMinutes != 60 || cfg.Garage.Thresholds.CounterQuietRecoveryMinutes != 60 || cfg.Garage.Thresholds.CounterBurstCrit != 10 {
		t.Errorf("unexpected counter threshold defaults: %+v", cfg.Garage.Thresholds)
	}
	if cfg.Alarm.Enabled == nil || *cfg.Alarm.Enabled {
		t.Errorf("Alarm.Enabled should be false")
	}
	if cfg.Alarm.Interval == nil || *cfg.Alarm.Interval != 5 {
		t.Errorf("Alarm.Interval should be 5")
	}
}

func TestDiscoverTomlPathOverride(t *testing.T) {
	dir := t.TempDir()
	custom := filepath.Join(dir, "custom.toml")
	if err := os.WriteFile(custom, []byte("db_engine = \"lmdb\"\n"), 0600); err != nil {
		t.Fatal(err)
	}

	got, err := DiscoverTomlPath(custom)
	if err != nil || got != custom {
		t.Fatalf("DiscoverTomlPath(%q) = %q, %v", custom, got, err)
	}
	if _, err := DiscoverTomlPath(filepath.Join(dir, "missing.toml")); err == nil {
		t.Fatal("expected error for missing override path")
	}
}
