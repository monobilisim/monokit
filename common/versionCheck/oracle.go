package common

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strconv"
	"strings"
	"time"

	"github.com/rs/zerolog/log"
)

// oracleHome is an Oracle home holding a database server.
type oracleHome struct {
	Name string // ORACLE_HOME_NAME, e.g. OraDB12Home1
	Path string
}

const oracleAppPrefix = "Oracle Database ("

// OracleCheck records the version of each Oracle Database home.
func OracleCheck() {
	if runtime.GOOS != "windows" {
		return
	}
	homes, err := oracleHomes()
	if err != nil {
		log.Error().Err(err).Msg("Failed to list Oracle homes")
		addToVersionErrors(fmt.Errorf("Oracle Database: %w", err))
		return
	}
	if len(homes) == 0 {
		addToNotInstalled("Oracle Database")
		return
	}
	for _, h := range homes {
		version, err := oracleHomeVersion(h)
		if err != nil {
			log.Error().Err(err).Str("home", h.Path).Msg("Failed to get the Oracle Database version")
			addToVersionErrors(fmt.Errorf("Oracle Database (%s): %w", h.Name, err))
			continue
		}
		recordVersion(oracleAppPrefix+h.Name+")", oracleStoreKey(h.Name), version)
	}
}

func oracleStoreKey(home string) string {
	return "oracle_" + storeKeyUnsafe.ReplaceAllString(strings.ToLower(home), "_")
}

// oracleHomeVersion runs the home's `sqlplus -v`, which does not connect to
// any database.
func oracleHomeVersion(h oracleHome) (string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, filepath.Join(h.Path, "bin", "sqlplus.exe"), "-v")
	cmd.Env = append(os.Environ(), "ORACLE_HOME="+h.Path)
	out, err := cmd.CombinedOutput()
	if err != nil {
		return "", fmt.Errorf("sqlplus -v: %w", err)
	}
	version := parseSQLPlusVersion(string(out))
	if version == "" {
		return "", fmt.Errorf("could not parse sqlplus -v output %q", strings.TrimSpace(string(out)))
	}
	return version, nil
}

var (
	// 18c and later print the release update on a line of its own:
	//
	//	SQL*Plus: Release 19.0.0.0.0 - Production
	//	Version 19.24.0.0.0
	sqlplusVersionRegex = regexp.MustCompile(`(?m)^\s*Version\s+(\d+(?:\.\d+)+)`)
	// 12c and earlier only print the release: SQL*Plus: Release 12.1.0.2.0 Production
	sqlplusReleaseRegex = regexp.MustCompile(`Release\s+(\d+(?:\.\d+)+)`)
)

func parseSQLPlusVersion(out string) string {
	if m := sqlplusVersionRegex.FindStringSubmatch(out); m != nil {
		return m[1]
	}
	if m := sqlplusReleaseRegex.FindStringSubmatch(out); m != nil {
		return m[1]
	}
	return ""
}

// normalizeOracleVersion trims an Oracle version to the form endoflife.date
// and NVD use. Releases up to 12.2 are named by four numbers (12.1.0.2.0 ->
// 12.1.0.2); 18c and later by year and release update (19.24.0.0.0 -> 19.24),
// and 23ai by three (23.26.4.0.0 -> 23.26.4).
func normalizeOracleVersion(version string) string {
	parts := strings.Split(normalizeVersionForCPE(version), ".")
	major, err := strconv.Atoi(parts[0])
	if err != nil {
		return version
	}
	keep := 4
	switch {
	case major >= 23:
		keep = 3
	case major >= 18:
		keep = 2
	}
	if len(parts) > keep {
		parts = parts[:keep]
	}
	return strings.Join(parts, ".")
}
