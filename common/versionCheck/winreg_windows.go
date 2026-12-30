//go:build windows

package common

import (
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"golang.org/x/sys/windows/registry"
)

// windowsOSInfo reads the running Windows release from the registry.
func windowsOSInfo() (windowsHostInfo, error) {
	k, err := registry.OpenKey(registry.LOCAL_MACHINE, `SOFTWARE\Microsoft\Windows NT\CurrentVersion`, registry.QUERY_VALUE)
	if err != nil {
		return windowsHostInfo{}, err
	}
	defer k.Close()

	var info windowsHostInfo
	info.ProductName, _, _ = k.GetStringValue("ProductName")
	info.DisplayVersion, _, _ = k.GetStringValue("DisplayVersion")
	info.EditionID, _, _ = k.GetStringValue("EditionID")
	info.InstallationType, _, _ = k.GetStringValue("InstallationType")
	build, _, err := k.GetStringValue("CurrentBuildNumber")
	if err != nil {
		return windowsHostInfo{}, err
	}
	if info.Build, err = strconv.Atoi(build); err != nil {
		return windowsHostInfo{}, err
	}
	ubr, _, err := k.GetIntegerValue("UBR")
	if err != nil {
		return windowsHostInfo{}, err
	}
	info.UBR = int(ubr)

	info.IIS = serviceKeyExists("W3SVC")
	if ts, err := registry.OpenKey(registry.LOCAL_MACHINE, `SYSTEM\CurrentControlSet\Control\Terminal Server`, registry.QUERY_VALUE); err == nil {
		deny, _, err := ts.GetIntegerValue("fDenyTSConnections")
		info.RDP = err == nil && deny == 0
		ts.Close()
	}
	return info, nil
}

func serviceKeyExists(name string) bool {
	k, err := registry.OpenKey(registry.LOCAL_MACHINE, `SYSTEM\CurrentControlSet\Services\`+name, registry.QUERY_VALUE)
	if err != nil {
		return false
	}
	k.Close()
	return true
}

// sqlServerInstances lists the installed SQL Server Database Engine instances
// with the build each one runs. 32-bit instances on 64-bit Windows register
// under WOW6432Node.
func sqlServerInstances() ([]sqlServerInstance, error) {
	var instances []sqlServerInstance
	seen := make(map[string]bool)
	for _, access := range []uint32{registry.WOW64_64KEY, registry.WOW64_32KEY} {
		names, err := registry.OpenKey(registry.LOCAL_MACHINE, `SOFTWARE\Microsoft\Microsoft SQL Server\Instance Names\SQL`, registry.QUERY_VALUE|access)
		if errors.Is(err, registry.ErrNotExist) {
			continue
		}
		if err != nil {
			return instances, err
		}
		valueNames, err := names.ReadValueNames(0)
		if err != nil {
			names.Close()
			return instances, err
		}
		for _, name := range valueNames {
			id, _, err := names.GetStringValue(name)
			if err != nil || seen[id] {
				continue
			}
			seen[id] = true
			inst := sqlServerInstance{Name: name, ID: id}
			inst.Version, inst.Edition = sqlServerInstanceBuild(id, access)
			instances = append(instances, inst)
		}
		names.Close()
	}
	return instances, nil
}

// sqlServerInstanceBuild returns the build an instance runs: Setup\PatchLevel
// follows cumulative updates, Setup\Version stays at the base release.
func sqlServerInstanceBuild(id string, access uint32) (version, edition string) {
	base := `SOFTWARE\Microsoft\Microsoft SQL Server\` + id
	if k, err := registry.OpenKey(registry.LOCAL_MACHINE, base+`\Setup`, registry.QUERY_VALUE|access); err == nil {
		edition, _, _ = k.GetStringValue("Edition")
		version, _, _ = k.GetStringValue("PatchLevel")
		if version == "" {
			version, _, _ = k.GetStringValue("Version")
		}
		k.Close()
	}
	if version == "" {
		if k, err := registry.OpenKey(registry.LOCAL_MACHINE, base+`\MSSQLServer\CurrentVersion`, registry.QUERY_VALUE|access); err == nil {
			version, _, _ = k.GetStringValue("CurrentVersion")
			k.Close()
		}
	}
	return strings.TrimSpace(version), edition
}

// oracleHomes lists the Oracle homes registered under HKLM\SOFTWARE\ORACLE
// that hold a database server; client-only homes have no oracle.exe.
func oracleHomes() ([]oracleHome, error) {
	root, err := registry.OpenKey(registry.LOCAL_MACHINE, `SOFTWARE\ORACLE`, registry.ENUMERATE_SUB_KEYS|registry.WOW64_64KEY)
	if errors.Is(err, registry.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	defer root.Close()

	subkeys, err := root.ReadSubKeyNames(0)
	if err != nil {
		return nil, err
	}
	var homes []oracleHome
	for _, sub := range subkeys {
		if !strings.HasPrefix(strings.ToUpper(sub), "KEY_") {
			continue
		}
		k, err := registry.OpenKey(root, sub, registry.QUERY_VALUE)
		if err != nil {
			continue
		}
		path, _, _ := k.GetStringValue("ORACLE_HOME")
		name, _, _ := k.GetStringValue("ORACLE_HOME_NAME")
		k.Close()
		if path == "" {
			continue
		}
		if name == "" {
			name = sub[len("KEY_"):]
		}
		if _, err := os.Stat(filepath.Join(path, "bin", "oracle.exe")); err != nil {
			continue
		}
		homes = append(homes, oracleHome{Name: name, Path: path})
	}
	return homes, nil
}
