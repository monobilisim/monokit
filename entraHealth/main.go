// Package entraHealth watches the client secrets of Microsoft Entra ID (and
// on-prem AD FS) OAuth apps, which cannot be created without an expiry, and
// alarms before they run out.
package entraHealth

import (
	"fmt"
	"time"

	"github.com/monobilisim/monokit/common"
	"github.com/monobilisim/monokit/common/health"
	"github.com/rs/zerolog/log"
	"github.com/spf13/cobra"
)

func init() {
	common.RegisterComponent(common.Component{
		Name:       "entraHealth",
		EntryPoint: Main,
		Platform:   "any",
		AutoDetect: func() bool { return common.ConfExists(configName) },
	})
	health.Register(&Provider{})
}

func Main(cmd *cobra.Command, args []string) {
	common.ScriptName = "entraHealth"
	common.TmpDir = common.TmpDir + "entraHealth"
	common.Init()

	common.WrapperGetServiceStatus("entraHealth")

	data := collect(time.Now())

	if err := common.PostHostHealth("entraHealth", data); err != nil {
		log.Error().Err(err).Str("component", "entraHealth").Msg("Failed to POST health data")
	}

	fmt.Println(common.DisplayBox("monokit entraHealth", data.Render()))
}

func collect(now time.Time) *HealthData {
	data := &HealthData{LastChecked: now.Format("2006-01-02 15:04:05")}

	cfg, err := loadConfig(configDirs()...)
	if err != nil {
		data.Error = err.Error()
		log.Error().Err(err).Str("component", "entraHealth").Msg("Failed to load config")
		common.AlarmCheckDown("entraHealth_config", "Cannot read entra.yml: "+err.Error(), false, "", "")
		return data
	}
	common.AlarmCheckUp("entraHealth_config", "entra.yml can be read again.", false)
	data.NotifyDays = cfg.NotifyDays

	st := healthDBStore{}
	alarms := commonAlarms{}
	targets := resolveTargets(cfg.Apps)
	results := runChecks(targets, cfg, st, now)

	names := make(map[string]bool, len(results))
	for i := range results {
		r := &results[i]
		names[r.Name] = true
		level := derive(r, cfg.NotifyDays, now)
		evaluateAlarms(r, level, st, alarms)
	}
	cleanupStale(st, alarms, names)

	data.Apps = results
	return data
}

// Provider serves entraHealth data to the health API.
type Provider struct{}

func (p *Provider) Name() string { return "entraHealth" }

func (p *Provider) Collect(_ string) (interface{}, error) {
	return collect(time.Now()), nil
}
