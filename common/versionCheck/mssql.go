package common

import (
	"fmt"
	"regexp"
	"runtime"
	"strings"

	"github.com/rs/zerolog/log"
)

// sqlServerInstance is an installed SQL Server Database Engine instance.
type sqlServerInstance struct {
	Name    string // instance name, MSSQLSERVER for the default instance
	ID      string // e.g. MSSQL16.MSSQLSERVER
	Version string // build, e.g. 16.0.4135.4
	Edition string
}

const sqlServerAppPrefix = "SQL Server ("

// SQLServerCheck records the build of each SQL Server instance.
func SQLServerCheck() {
	if runtime.GOOS != "windows" {
		return
	}
	instances, err := sqlServerInstances()
	if err != nil {
		log.Error().Err(err).Msg("Failed to list SQL Server instances")
		addToVersionErrors(fmt.Errorf("SQL Server: %w", err))
	}
	recorded := 0
	for _, inst := range instances {
		if inst.Version == "" {
			log.Warn().Str("instance", inst.Name).Msg("SQL Server instance has no build in the registry")
			continue
		}
		recordVersion(sqlServerAppName(inst.Name), sqlServerStoreKey(inst.Name), inst.Version)
		recorded++
	}
	if recorded == 0 && err == nil {
		addToNotInstalled("SQL Server")
	}
}

func sqlServerAppName(instance string) string {
	return sqlServerAppPrefix + instance + ")"
}

var storeKeyUnsafe = regexp.MustCompile(`[^a-z0-9]+`)

func sqlServerStoreKey(instance string) string {
	return "mssql_" + storeKeyUnsafe.ReplaceAllString(strings.ToLower(instance), "_")
}

// sqlServerCPEProducts maps a SQL Server major version to its NVD product.
var sqlServerCPEProducts = map[string]string{
	"11": "sql_server_2012",
	"12": "sql_server_2014",
	"13": "sql_server_2016",
	"14": "sql_server_2017",
	"15": "sql_server_2019",
	"16": "sql_server_2022",
	"17": "sql_server_2025",
}

func sqlServerCPEProduct(version string) (string, bool) {
	major, _, _ := strings.Cut(version, ".")
	p, ok := sqlServerCPEProducts[major]
	return p, ok
}

// matchSQLServerCycle picks the endoflife.date cycle of a SQL Server build.
// Releases up to 2016 have a cycle per service pack ("13.0-sp2", "13.0-sp3")
// whose builds share the major version, so the cycle is the one with the
// lowest latest build at or above the installed one. A build newer than every
// listed one belongs to the newest cycle of its major version.
func matchSQLServerCycle(cycles []EOLCycle, version string) *EOLCycle {
	t := versionTokenRegex.FindAllString(version, -1)
	if len(t) < 2 {
		return nil
	}
	major := t[0] + "." + t[1]

	var match, newest *EOLCycle
	for i := range cycles {
		c := &cycles[i]
		base, _, _ := strings.Cut(c.Cycle, "-")
		if compareVersions(base, major) != 0 {
			continue
		}
		latest := normalizeVersionForEOL("mssqlserver", c.Latest)
		if newest == nil || compareVersions(latest, normalizeVersionForEOL("mssqlserver", newest.Latest)) > 0 {
			newest = c
		}
		if compareVersions(latest, version) < 0 {
			continue
		}
		if match == nil || compareVersions(latest, normalizeVersionForEOL("mssqlserver", match.Latest)) < 0 {
			match = c
		}
	}
	if match != nil {
		return match
	}
	return newest
}

// sqlServerTargetBuild returns the build a SQL Server instance should move
// to. Microsoft ships two update tracks per release: GDR (security fixes
// only, low build numbers) and CU (all fixes, higher build numbers). An
// instance at or below the latest GDR build is on the GDR track, or at RTM
// and free to join it, and is told about the latest GDR; any other is on the
// CU track.
func sqlServerTargetBuild(c *EOLCycle, version string) string {
	if c.LatestGdr != "" && compareVersions(version, normalizeVersionForEOL("mssqlserver", c.LatestGdr)) <= 0 {
		return c.LatestGdr
	}
	return c.Latest
}
