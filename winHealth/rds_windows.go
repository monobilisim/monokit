//go:build windows

package winHealth

import (
	"errors"
	"sort"
	"time"

	"github.com/rs/zerolog/log"
	"github.com/yusufpapurcu/wmi"
	"golang.org/x/sys/windows/svc"
	"golang.org/x/sys/windows/svc/mgr"
)

const (
	tsNamespace           = `root\cimv2\TerminalServices`
	licenseServerService  = "TermServLicensing"
	licenseNamespace      = `root\cimv2`
	activationActivated   = 0 // Win32_TSLicenseServer.GetActivationStatus
	activationUnactivated = 1
)

// collectRDS reads the RDS licensing state of this host, or returns nil when
// it is neither a Remote Desktop Session Host nor an RD license server.
func collectRDS() *RDSInfo {
	info := &RDSInfo{SessionHost: collectSessionHost(), LicenseServer: collectLicenseServer()}
	if info.SessionHost == nil && info.LicenseServer == nil {
		return nil
	}
	return info
}

type tsSetting struct {
	TerminalServerMode uint32
	LicensingType      uint32
}

func collectSessionHost() *RDSSessionHost {
	var settings []tsSetting
	err := wmi.QueryNamespace("SELECT TerminalServerMode, LicensingType FROM Win32_TerminalServiceSetting", &settings, tsNamespace)
	if err != nil {
		log.Warn().Err(err).Msg("Cannot read the Remote Desktop settings; RDS licensing of a Session Host is not checked")
		return nil
	}
	if len(settings) == 0 || settings[0].TerminalServerMode != tsModeAppServer {
		return nil
	}

	sh := &RDSSessionHost{
		LicensingType: settings[0].LicensingType,
		LicensingMode: licensingModeName(settings[0].LicensingType),
		GraceDaysLeft: -1,
	}
	err = withWMIInstance(tsNamespace, "Win32_TerminalServiceSetting", func(inst wmiInstance) error {
		if out, release, err := inst.call("GetGracePeriodDays", nil); err == nil {
			if days, ok := out.uint("DaysLeft"); ok {
				sh.GraceDaysLeft = int(days)
			}
			release()
		} else {
			log.Warn().Err(err).Msg("Cannot read the RDS licensing grace period")
		}

		out, release, err := inst.call("GetSpecifiedLicenseServerList", nil)
		if err != nil {
			return err
		}
		names := out.strings("SpecifiedLSList")
		release()

		for _, name := range names {
			link := RDSLicenseServerLink{Name: name, Status: lsStatusNotChecked}
			// Takes about 20 seconds for a license server that cannot be reached.
			out, release, err := inst.call("GetTStoLSConnectivityStatus", map[string]any{"ServerName": name})
			if err == nil {
				if s, ok := out.uint("TStoLSConnectivityStatus"); ok {
					link.Status = s
				}
				release()
			} else {
				log.Warn().Err(err).Str("server", name).Msg("Cannot check the RD license server")
			}
			link.StatusName = lsConnectivityName(link.Status)
			link.Valid = lsConnectivityValid(link.Status)
			sh.LicenseServers = append(sh.LicenseServers, link)
		}
		return nil
	})
	if err != nil {
		log.Error().Err(err).Msg("Cannot read the RD license servers of this Session Host")
		sh.Error = "cannot read the license servers: " + err.Error()
	}
	return sh
}

type tsKeyPack struct {
	KeyPackId         uint32
	KeyPackType       uint32
	TypeAndModel      string
	ProductVersion    string
	TotalLicenses     uint32
	AvailableLicenses uint32
	IssuedLicenses    uint32
	ExpirationDate    time.Time
}

type tsIssuedLicense struct {
	ExpirationDate time.Time
}

func collectLicenseServer() *RDSLicenseServer {
	state, installed := serviceState(licenseServerService)
	if !installed {
		return nil
	}
	ls := &RDSLicenseServer{ServiceState: state}
	if state != "Running" {
		return ls
	}

	err := withWMIInstance(licenseNamespace, "Win32_TSLicenseServer", func(inst wmiInstance) error {
		out, release, err := inst.call("GetActivationStatus", nil)
		if err != nil {
			return err
		}
		defer release()
		status, ok := out.uint("ActivationStatus")
		if !ok {
			return errors.New("no ActivationStatus")
		}
		switch status {
		case activationActivated, activationUnactivated:
			activated := status == activationActivated
			ls.Activated = &activated
		default:
			log.Warn().Uint32("status", status).Msg("Unknown RD license server activation status")
		}
		return nil
	})
	if err != nil {
		log.Warn().Err(err).Msg("Cannot read the RD license server activation status")
	}

	var packs []tsKeyPack
	err = wmi.QueryNamespace("SELECT KeyPackId, KeyPackType, TypeAndModel, ProductVersion, TotalLicenses, AvailableLicenses, IssuedLicenses, ExpirationDate FROM Win32_TSLicenseKeyPack", &packs, licenseNamespace)
	if err != nil {
		log.Error().Err(err).Msg("Cannot read the RDS CAL packs")
		ls.Error = "cannot read the CAL packs: " + err.Error()
		return ls
	}
	for _, p := range packs {
		ls.KeyPacks = append(ls.KeyPacks, CALPack{
			ID:             p.KeyPackId,
			Type:           p.KeyPackType,
			TypeAndModel:   p.TypeAndModel,
			ProductVersion: p.ProductVersion,
			Total:          p.TotalLicenses,
			Available:      p.AvailableLicenses,
			Issued:         p.IssuedLicenses,
			Expires:        p.ExpirationDate,
		})
	}
	sort.Slice(ls.KeyPacks, func(i, j int) bool { return ls.KeyPacks[i].ID < ls.KeyPacks[j].ID })

	var temps []tsIssuedLicense
	// LicenseStatus 1 is a temporary license.
	err = wmi.QueryNamespace("SELECT ExpirationDate FROM Win32_TSIssuedLicense WHERE LicenseStatus = 1", &temps, licenseNamespace)
	if err != nil {
		log.Warn().Err(err).Msg("Cannot read the temporary RDS licenses")
	}
	ls.TemporaryLicenses = len(temps)
	for _, t := range temps {
		if t.ExpirationDate.IsZero() {
			continue
		}
		if ls.FirstTemporaryExpiry == nil || t.ExpirationDate.Before(*ls.FirstTemporaryExpiry) {
			exp := t.ExpirationDate
			ls.FirstTemporaryExpiry = &exp
		}
	}
	return ls
}

// serviceState reports the state of a service and whether it is installed.
func serviceState(name string) (string, bool) {
	m, err := mgr.Connect()
	if err != nil {
		log.Warn().Err(err).Msg("Cannot connect to the service manager")
		return "", false
	}
	defer m.Disconnect()
	s, err := m.OpenService(name)
	if err != nil {
		return "", false
	}
	defer s.Close()
	status, err := s.Query()
	if err != nil {
		return "Unknown", true
	}
	switch status.State {
	case svc.Running:
		return "Running", true
	case svc.Stopped:
		return "Stopped", true
	case svc.StartPending:
		return "Starting", true
	case svc.StopPending:
		return "Stopping", true
	case svc.Paused:
		return "Paused", true
	}
	return "Unknown", true
}
