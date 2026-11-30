package common

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"

	monocommon "github.com/monobilisim/monokit/common"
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
// compares with the stored value, creates news on change, and persists it. It
// then alarms if a running server is older than its installed binary.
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

	var version string
	var lastErr error
	for _, bin := range candidates {
		v, err := postgresBinaryVersion(bin)
		if err != nil {
			lastErr = err
			continue
		}
		if version == "" || compareVersions(v, version) > 0 {
			version = v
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

	checkPostgresRestart()
}

// checkPostgresRestart alarms when a running postgres is older than its binary
// on disk. A package upgrade replaces the binary but, on Patroni nodes, does not
// restart postgres, so the old version keeps running until `patronictl restart`.
//
// /proc/<pid>/exe still reaches the file the process was started from even after
// the upgrade unlinked it, so running it with --version gives the running
// version without database credentials. Each process is compared with its own
// path, so an older major running next to a newer installed major is not
// reported. Reading other users' /proc/<pid>/exe needs root; without it nothing
// is found and the alarm state is left untouched.
func checkPostgresRestart() {
	entries, err := os.ReadDir("/proc")
	if err != nil {
		return
	}
	selfNS, _ := os.Readlink("/proc/self/ns/mnt")

	seen := map[string]bool{}
	var outdated []string
	var running string
	for _, e := range entries {
		pid := e.Name()
		if pid[0] < '0' || pid[0] > '9' {
			continue
		}

		// The kernel appends " (deleted)" once the file was unlinked. Backends
		// are forked from the postmaster and share its target, so this dedupes
		// them into one entry per server binary.
		target, err := os.Readlink("/proc/" + pid + "/exe")
		if err != nil || seen[target] {
			continue
		}
		path := strings.TrimSuffix(target, " (deleted)")
		if filepath.Base(path) != "postgres" {
			continue
		}
		// Containerised postgres resolves its path inside its own rootfs.
		if ns, _ := os.Readlink("/proc/" + pid + "/ns/mnt"); ns != selfNS {
			continue
		}
		seen[target] = true

		runningVersion, err := postgresBinaryVersion("/proc/" + pid + "/exe")
		if err != nil {
			log.Error().Err(err).Str("binary", path).Msg("Error getting running PostgreSQL version")
			continue
		}
		installedVersion, err := postgresBinaryVersion(path)
		if err != nil {
			log.Error().Err(err).Str("binary", path).Msg("Error getting installed PostgreSQL version")
			continue
		}

		running = runningVersion
		if compareVersions(runningVersion, installedVersion) < 0 {
			outdated = append(outdated, fmt.Sprintf("running %s, installed %s (%s)", runningVersion, installedVersion, path))
		}
	}

	if len(outdated) > 0 {
		msg := "PostgreSQL restart required: " + strings.Join(outdated, "; ")
		if _, err := os.Stat("/etc/patroni/patroni.yml"); err == nil {
			msg += ". Restart through Patroni with `patronictl restart`."
		}
		log.Warn().Msg(msg)
		addToVersionErrors(fmt.Errorf("%s", msg))
		monocommon.AlarmCheckDown("postgres_restart_required", msg, false, "", "")
	} else if running != "" {
		monocommon.AlarmCheckUp("postgres_restart_required", "PostgreSQL restarted and is now running the installed version "+running, false)
	}
}

// postgresBinaryVersion runs `<bin> --version`. postgres answers --version
// before its refuse-to-run-as-root check, so this works as root.
func postgresBinaryVersion(bin string) (string, error) {
	out, err := exec.Command(bin, "--version").Output()
	if err != nil {
		return "", err
	}
	m := pgVersionRegex.FindStringSubmatch(string(out))
	if m == nil {
		return "", fmt.Errorf("unexpected output from %s: %q", bin, strings.TrimSpace(string(out)))
	}
	return m[1], nil
}
