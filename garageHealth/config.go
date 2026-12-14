//go:build linux

package garageHealth

import (
	"fmt"
	"os"
	"strings"

	"github.com/monobilisim/monokit/common"
	"github.com/rs/zerolog/log"
	"github.com/spf13/viper"
)

const (
	defaultAPICheckIntervalMinutes    = 5
	defaultBucketCheckIntervalMinutes = 15
)

func intPtr(v int) *int { return &v }

func defaultGarageConfig() GarageConfig {
	return GarageConfig{
		Garage: GarageSection{
			ServiceName:                "garage.service",
			TimeoutSeconds:             15,
			ClusterName:                "",
			ClusterRole:                "auto",
			APICheckIntervalMinutes:    intPtr(defaultAPICheckIntervalMinutes),
			BucketCheckIntervalMinutes: intPtr(defaultBucketCheckIntervalMinutes),
			Thresholds: ThresholdsSection{
				HealthWarnMs:                500,
				HealthCritMs:                2000,
				LMDBFreelistWarnMB:          5,
				LMDBFreelistCritMB:          15,
				LMDBMapWarnPct:              85,
				LMDBMapCritPct:              90,
				MetadataDiskWarnPct:         80,
				MetadataDiskCritPct:         90,
				DataDiskWarnPct:             85,
				DataDiskCritPct:             95,
				BucketSizeWarnPct:           90,
				BucketSizeCritPct:           95,
				BucketObjectsWarnPct:        90,
				BucketObjectsCritPct:        95,
				UnfinishedMultipartWarnGB:   10,
				BlockErrorsUnrefWarn:        10000,
				RPCConnWarn:                 1000,
				ResyncQueueWarn:             0,
				WorkerConsecutiveErrorsWarn: 5,
				CounterDigestMinutes:        60,
				CounterQuietRecoveryMinutes: 60,
				CounterBurstCrit:            10,
			},
		},
	}
}

// loadGarageConfigFrom uses a fresh Viper instance so global.yml keys do not leak into garage.yml.
func loadGarageConfigFrom(paths ...string) (GarageConfig, error) {
	cfg := defaultGarageConfig()

	v := viper.New()
	v.SetConfigName("garage")
	v.SetConfigType("yaml")
	if len(paths) == 0 {
		v.AddConfigPath("/etc/mono")
	} else {
		for _, p := range paths {
			v.AddConfigPath(p)
		}
	}

	if err := v.ReadInConfig(); err != nil {
		return cfg, fmt.Errorf("read garage config: %w", err)
	}

	settings := v.AllSettings()
	expandEnvRecursive(settings)
	for k, val := range settings {
		v.Set(k, val)
	}

	if err := v.Unmarshal(&cfg); err != nil {
		return cfg, fmt.Errorf("unmarshal garage config: %w", err)
	}

	applyConfigDefaults(&cfg)
	return cfg, nil
}

func loadGarageConfigOrDefault() GarageConfig {
	if !common.ConfExists("garage") {
		return defaultGarageConfig()
	}
	cfg, err := loadGarageConfigFrom("/etc/mono")
	if err != nil {
		log.Error().Err(err).Str("component", "garageHealth").Msg("Failed to load garage config, using defaults")
		return defaultGarageConfig()
	}
	return cfg
}

func applyConfigDefaults(cfg *GarageConfig) {
	def := defaultGarageConfig()
	if cfg.Garage.ServiceName == "" {
		cfg.Garage.ServiceName = def.Garage.ServiceName
	}
	if cfg.Garage.TimeoutSeconds <= 0 {
		cfg.Garage.TimeoutSeconds = def.Garage.TimeoutSeconds
	}
	cfg.Garage.ClusterName = strings.TrimSpace(cfg.Garage.ClusterName)
	role := strings.ToLower(strings.TrimSpace(cfg.Garage.ClusterRole))
	if role != "auto" && role != "leader" && role != "local" {
		role = def.Garage.ClusterRole
	}
	cfg.Garage.ClusterRole = role

	t := &cfg.Garage.Thresholds
	dt := def.Garage.Thresholds
	if t.HealthWarnMs <= 0 {
		t.HealthWarnMs = dt.HealthWarnMs
	}
	if t.HealthCritMs <= 0 {
		t.HealthCritMs = dt.HealthCritMs
	}
	if t.LMDBFreelistWarnMB <= 0 {
		t.LMDBFreelistWarnMB = dt.LMDBFreelistWarnMB
	}
	if t.LMDBFreelistCritMB <= 0 {
		t.LMDBFreelistCritMB = dt.LMDBFreelistCritMB
	}
	if t.LMDBMapWarnPct <= 0 {
		t.LMDBMapWarnPct = dt.LMDBMapWarnPct
	}
	if t.LMDBMapCritPct <= 0 {
		t.LMDBMapCritPct = dt.LMDBMapCritPct
	}
	if t.MetadataDiskWarnPct <= 0 {
		t.MetadataDiskWarnPct = dt.MetadataDiskWarnPct
	}
	if t.MetadataDiskCritPct <= 0 {
		t.MetadataDiskCritPct = dt.MetadataDiskCritPct
	}
	if t.DataDiskWarnPct <= 0 {
		t.DataDiskWarnPct = dt.DataDiskWarnPct
	}
	if t.DataDiskCritPct <= 0 {
		t.DataDiskCritPct = dt.DataDiskCritPct
	}
	if t.BucketSizeWarnPct <= 0 {
		t.BucketSizeWarnPct = dt.BucketSizeWarnPct
	}
	if t.BucketSizeCritPct <= 0 {
		t.BucketSizeCritPct = dt.BucketSizeCritPct
	}
	if t.BucketObjectsWarnPct <= 0 {
		t.BucketObjectsWarnPct = dt.BucketObjectsWarnPct
	}
	if t.BucketObjectsCritPct <= 0 {
		t.BucketObjectsCritPct = dt.BucketObjectsCritPct
	}
	if t.UnfinishedMultipartWarnGB <= 0 {
		t.UnfinishedMultipartWarnGB = dt.UnfinishedMultipartWarnGB
	}
	if t.BlockErrorsUnrefWarn <= 0 {
		t.BlockErrorsUnrefWarn = dt.BlockErrorsUnrefWarn
	}
	if t.RPCConnWarn <= 0 {
		t.RPCConnWarn = dt.RPCConnWarn
	}
	// 0 disables resync_queue_warn (display-only); only clamp negative values.
	if t.ResyncQueueWarn < 0 {
		t.ResyncQueueWarn = 0
	}
	if t.WorkerConsecutiveErrorsWarn <= 0 {
		t.WorkerConsecutiveErrorsWarn = dt.WorkerConsecutiveErrorsWarn
	}
	if t.CounterDigestMinutes <= 0 {
		t.CounterDigestMinutes = dt.CounterDigestMinutes
	}
	if t.CounterQuietRecoveryMinutes <= 0 {
		t.CounterQuietRecoveryMinutes = dt.CounterQuietRecoveryMinutes
	}
	if t.CounterBurstCrit <= 0 {
		t.CounterBurstCrit = dt.CounterBurstCrit
	}
}

func expandEnvRecursive(data map[string]interface{}) {
	for k, v := range data {
		switch val := v.(type) {
		case string:
			if strings.Contains(val, "$") {
				data[k] = os.ExpandEnv(val)
			}
		case map[string]interface{}:
			expandEnvRecursive(val)
		case []interface{}:
			for i, item := range val {
				if s, ok := item.(string); ok && strings.Contains(s, "$") {
					val[i] = os.ExpandEnv(s)
				}
			}
		}
	}
}

func apiCheckInterval(cfg GarageConfig) int {
	if cfg.Garage.APICheckIntervalMinutes == nil {
		return defaultAPICheckIntervalMinutes
	}
	if *cfg.Garage.APICheckIntervalMinutes < 0 {
		return 0
	}
	return *cfg.Garage.APICheckIntervalMinutes
}

func bucketCheckInterval(cfg GarageConfig) int {
	if cfg.Garage.BucketCheckIntervalMinutes == nil {
		return defaultBucketCheckIntervalMinutes
	}
	if *cfg.Garage.BucketCheckIntervalMinutes < 0 {
		return 0
	}
	return *cfg.Garage.BucketCheckIntervalMinutes
}

func isAlarmEnabled(cfg GarageConfig) bool {
	if cfg.Alarm.Enabled != nil {
		return *cfg.Alarm.Enabled
	}
	return common.Config.Alarm.Enabled
}

func alarmInterval(cfg GarageConfig) float64 {
	if cfg.Alarm.Interval != nil {
		return *cfg.Alarm.Interval
	}
	return common.Config.Alarm.Interval
}

func alarmUpInterval(cfg GarageConfig) float64 {
	if cfg.Alarm.UpInterval != nil {
		return *cfg.Alarm.UpInterval
	}
	return 0
}
