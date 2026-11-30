package common

import (
	"fmt"
	"os/exec"
	"path/filepath"
	"regexp"

	"github.com/rs/zerolog/log"
)

// pgVersionRegex parses `postgres --version`, e.g.
//
//	postgres (PostgreSQL) 16.4 (Ubuntu 16.4-1.pgdg22.04+1)
var pgVersionRegex = regexp.MustCompile(`\(PostgreSQL\)\s+(\d+(?:\.\d+)*)`)

// pgBinaryGlobs lists where distributions install the server binary. None of
// them is on root's PATH on Debian or RHEL, so LookPath alone would miss them.
var pgBinaryGlobs = []string{
	"/usr/lib/postgresql/*/bin/postgres", // Debian/Ubuntu
	"/usr/pgsql-*/bin/postgres",          // RHEL PGDG
	"/usr/local/pgsql/bin/postgres",      // source builds
}

// PostgresCheck detects the newest installed PostgreSQL server version,
// compares with the stored value, creates news on change, and persists it.
func PostgresCheck() {
	var candidates []string
	if p, err := exec.LookPath("postgres"); err == nil {
		candidates = append(candidates, p)
	}
	for _, g := range pgBinaryGlobs {
		matches, _ := filepath.Glob(g)
		candidates = append(candidates, matches...)
	}

	if len(candidates) == 0 {
		log.Debug().Msg("postgres binary not found, skipping PostgreSQL version check")
		addToNotInstalled("PostgreSQL")
		return
	}

	// postgres answers --version before its refuse-to-run-as-root check.
	var version string
	var lastErr error
	for _, bin := range candidates {
		out, err := exec.Command(bin, "--version").Output()
		if err != nil {
			lastErr = err
			continue
		}
		m := pgVersionRegex.FindStringSubmatch(string(out))
		if m == nil {
			lastErr = fmt.Errorf("unexpected output from %s: %q", bin, string(out))
			continue
		}
		if version == "" || compareVersions(m[1], version) > 0 {
			version = m[1]
		}
	}

	if version == "" {
		log.Error().Err(lastErr).Msg("Error getting PostgreSQL version")
		addToVersionErrors(fmt.Errorf("Error getting PostgreSQL version: %v", lastErr))
		return
	}

	// Stored under "postgresql", not "postgres": root's old "postgres" entry was
	// never refreshed (pgsqlHealth wrote to the postgres user's healthdb), so
	// comparing against it would post a stale "updated" news on every host.
	recordVersion("PostgreSQL", "postgresql", version)
}
