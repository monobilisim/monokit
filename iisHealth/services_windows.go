//go:build windows

package iisHealth

import (
	"golang.org/x/sys/windows"
	"golang.org/x/sys/windows/svc"
	"golang.org/x/sys/windows/svc/mgr"
)

// queryServices reports the state of each named service.
func queryServices(names []string) ([]ServiceInfo, error) {
	m, err := mgr.Connect()
	if err != nil {
		return nil, err
	}
	defer m.Disconnect()

	infos := make([]ServiceInfo, 0, len(names))
	for _, name := range names {
		info := ServiceInfo{Name: name, DisplayName: name}
		s, err := m.OpenService(name)
		if err != nil {
			infos = append(infos, info)
			continue
		}
		info.Installed = true
		if cfg, err := s.Config(); err == nil {
			if cfg.DisplayName != "" {
				info.DisplayName = cfg.DisplayName
			}
			info.StartType = startTypeName(cfg.StartType)
		}
		if status, err := s.Query(); err == nil {
			info.State = stateName(status.State)
		} else {
			info.State = "Unknown"
		}
		s.Close()
		infos = append(infos, info)
	}
	return infos, nil
}

// serviceInstalled reports whether the service exists.
func serviceInstalled(name string) bool {
	m, err := mgr.Connect()
	if err != nil {
		return false
	}
	defer m.Disconnect()
	s, err := m.OpenService(name)
	if err != nil {
		return false
	}
	s.Close()
	return true
}

func stateName(state svc.State) string {
	switch state {
	case svc.Running:
		return "Running"
	case svc.Stopped:
		return "Stopped"
	case svc.StartPending:
		return "Starting"
	case svc.StopPending:
		return "Stopping"
	case svc.Paused:
		return "Paused"
	case svc.PausePending:
		return "Pausing"
	case svc.ContinuePending:
		return "Resuming"
	}
	return "Unknown"
}

func startTypeName(startType uint32) string {
	switch startType {
	case mgr.StartAutomatic:
		return "Automatic"
	case mgr.StartManual:
		return "Manual"
	case mgr.StartDisabled:
		return "Disabled"
	case windows.SERVICE_BOOT_START, windows.SERVICE_SYSTEM_START:
		return "System"
	}
	return "Unknown"
}
