//go:build !windows

package iisHealth

import "errors"

func queryServices(names []string) ([]ServiceInfo, error) {
	return nil, errors.New("IIS runs on Windows only")
}

func serviceInstalled(name string) bool { return false }
