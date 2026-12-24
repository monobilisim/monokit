// Package iisHealth watches the IIS web server on Windows: the W3SVC and WAS
// services, the application pools (which WAS stops after repeated worker
// failures, leaving their sites answering 503), the sites, and the expiry of
// the certificates on their HTTPS bindings.
package iisHealth

import (
	"fmt"
	"runtime"
	"strings"
	"time"

	"github.com/monobilisim/monokit/common"
	"github.com/monobilisim/monokit/common/health"
	"github.com/rs/zerolog/log"
	"github.com/spf13/cobra"
)

// iisServices are the services IIS runs on: W3SVC serves HTTP and needs WAS,
// which starts the worker processes of the application pools.
var iisServices = []string{"W3SVC", "WAS"}

func init() {
	common.RegisterComponent(common.Component{
		Name:       "iisHealth",
		EntryPoint: Main,
		Platform:   "windows",
		AutoDetect: installed,
	})
	health.Register(&Provider{})
}

// installed reports whether IIS is installed on this host.
func installed() bool {
	return runtime.GOOS == "windows" && serviceInstalled("W3SVC")
}

func Main(cmd *cobra.Command, args []string) {
	if runtime.GOOS != "windows" {
		fmt.Println("iisHealth is only supported on Windows.")
		return
	}

	common.ScriptName = "iisHealth"
	common.TmpDir = common.TmpDir + "iisHealth"
	common.Init()

	common.WrapperGetServiceStatus("iisHealth")

	data := collect(time.Now())

	if err := common.PostHostHealth("iisHealth", data); err != nil {
		log.Error().Err(err).Str("component", "iisHealth").Msg("Failed to POST health data")
	}

	fmt.Println(common.DisplayBox("monokit iisHealth", data.Render()))
}

func collect(now time.Time) *HealthData {
	data := &HealthData{LastChecked: now.Format("2006-01-02 15:04:05")}
	alarms := commonAlarms{}
	st := healthDBStore{}

	cfg, err := loadConfig(configDirs()...)
	if err != nil {
		data.ConfigError = err.Error()
		log.Error().Err(err).Str("component", "iisHealth").Msg("Failed to load config, using defaults")
		alarms.Down(keyConfig, "Cannot read iis.yml, using the defaults: "+err.Error(), false)
	} else {
		alarms.Up(keyConfig, "iis.yml can be read again.")
	}
	data.CertExpiryDays = cfg.CertExpiryDays

	services, err := queryServices(iisServices)
	if err != nil {
		data.Error = "Cannot query the IIS services: " + err.Error()
		log.Error().Err(err).Str("component", "iisHealth").Msg("Failed to query services")
		return data
	}
	data.Services = services
	for _, s := range services {
		if s.Name == "W3SVC" {
			data.Installed = s.Installed
		}
	}
	if !data.Installed {
		data.Error = "IIS is not installed on this host (there is no W3SVC service)."
		return data
	}

	w3svcRunning, wasRunning := evaluateServices(services, alarms)

	sites, pools, err := readIIS()
	if err != nil {
		data.Error = "Cannot read the IIS configuration: " + err.Error()
		log.Error().Err(err).Str("component", "iisHealth").Msg("Failed to read IIS")
		alarms.Down(keyRead, "Cannot read the IIS configuration with appcmd: "+err.Error(), false)
		return data
	}
	alarms.Up(keyRead, "The IIS configuration can be read again.")

	markPools(pools, cfg)
	markSites(sites, cfg)
	attachWASEvents(pools)
	data.AppPools = pools
	data.Sites = sites

	// Without WAS the pools' state is stale, and without W3SVC every site
	// reads "Unknown": the service alarm covers both, so their alarms are
	// left as they are until IIS runs again. A nil list tells closeRemoved
	// that kind was not checked.
	var checkedPools []AppPool
	if wasRunning {
		evaluatePools(pools, alarms)
		checkedPools = pools
	}
	var checkedSites []Site
	var certs []CertInfo
	if w3svcRunning {
		evaluateSites(sites, alarms)
		checkedSites = sites

		// With the checks turned off, certs stays empty and closeRemoved
		// closes the alarms of certificates checked before.
		certs = []CertInfo{}
		if cfg.certificatesEnabled() {
			var served []Site
			for _, s := range sites {
				if running(s.State) && !s.Excluded {
					served = append(served, s)
				}
			}
			certs = checkCertificates(certTargets(served), cfg.CertExpiryDays,
				time.Duration(cfg.CertTimeoutSeconds)*time.Second, now)
			evaluateCerts(certs, cfg.CertExpiryDays, st, alarms)
			data.Certificates = certs
		}
	}
	closeRemoved(checkedPools, checkedSites, certs, st, alarms)

	return data
}

// attachWASEvents adds the newest WAS event to each alarmed pool, which
// usually says why WAS stopped it.
func attachWASEvents(pools []AppPool) {
	alarmed := false
	for _, p := range pools {
		alarmed = alarmed || p.Alarm
	}
	if !alarmed {
		return
	}
	events, err := latestWASEvents()
	if err != nil {
		log.Warn().Err(err).Str("component", "iisHealth").Msg("Failed to read WAS events")
	}
	for i := range pools {
		if !pools[i].Alarm {
			continue
		}
		if ev, ok := events[strings.ToLower(pools[i].Name)]; ok {
			pools[i].LastEvent = &ev
		}
	}
}

// Provider serves iisHealth data to the health API.
type Provider struct{}

func (p *Provider) Name() string { return "iisHealth" }

func (p *Provider) Collect(_ string) (interface{}, error) {
	if runtime.GOOS != "windows" {
		return &HealthData{Error: "IIS runs on Windows only."}, nil
	}
	return collect(time.Now()), nil
}
