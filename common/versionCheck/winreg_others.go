//go:build !windows

package common

import "errors"

var errNotWindows = errors.New("only available on Windows")

func windowsOSInfo() (windowsHostInfo, error) { return windowsHostInfo{}, errNotWindows }

func sqlServerInstances() ([]sqlServerInstance, error) { return nil, errNotWindows }

func oracleHomes() ([]oracleHome, error) { return nil, errNotWindows }
