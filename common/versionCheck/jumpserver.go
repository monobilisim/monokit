package common

import (
	"archive/tar"
	"bytes"
	"fmt"
	"io"
	"os"
	"os/exec"
	"regexp"
	"strings"

	"github.com/rs/zerolog/log"
)

// jumpserverVersionRegex pulls CURRENT_VERSION out of JumpServer's config.txt.
// The installer writes plain unquoted "KEY=value" lines (scripts/gists/conf.sh),
// and values look like "v3.10.12" or, from v4 on, "v4.10.0-ce". It copies the
// configured VERSION verbatim, so a host set up with VERSION=latest records
// "latest" here too.
var jumpserverVersionRegex = regexp.MustCompile(`(?m)^[ \t]*CURRENT_VERSION=(.*)$`)

// jumpserverImageRegex matches the image a JumpServer container runs: core for
// installer deployments (every component shares its ${VERSION} tag, and core
// is the one that is always present) and jms_all for the all-in-one image,
// whose documented tag is "latest". The optional host prefix covers
// IMAGE_PULL_PREFIX pointing at a private registry. The tag is optional, since
// an untagged reference means latest, and so is a digest pin.
var jumpserverImageRegex = regexp.MustCompile(`(?i)(?:^|/)jumpserver/(?:core|jms_all)(?::([\w.-]+))?(?:@sha256:[0-9a-f]+)?$`)

// jumpserverConstPath is where the core image keeps const.py. The core
// Dockerfile stamps the release into its VERSION line at build time, and the
// all-in-one image copies core's filesystem whole, so both carry it.
const jumpserverConstPath = "/opt/jumpserver/apps/jumpserver/const.py"

// jumpserverConstVersionRegex reads that stamped line, e.g. VERSION = 'v5.2.1'.
var jumpserverConstVersionRegex = regexp.MustCompile(`(?m)^VERSION\s*=\s*['"]([^'"]+)['"]`)

// jumpserverEditionSuffix is the edition marker v4+ tags carry ("-ce", "-ee").
// It names the edition, not the release, and const.py leaves it out.
var jumpserverEditionSuffix = regexp.MustCompile(`(?i)-(?:ce|ee)$`)

// jumpserverReleaseRegex accepts a normalised version that names a release.
// Anything else (latest, dev, master) is a moving pointer that says nothing
// about what is deployed.
var jumpserverReleaseRegex = regexp.MustCompile(`^\d+\.\d+`)

// jumpserverConfigPath returns the installer's config file. const.sh resolves it
// as ${JS_CONFIG_DIR:-/opt/jumpserver/config}/config.txt, so honour the same
// override rather than hardcoding the default location.
func jumpserverConfigPath() string {
	configDir := os.Getenv("JS_CONFIG_DIR")
	if configDir == "" {
		configDir = "/opt/jumpserver/config"
	}

	return configDir + "/config.txt"
}

// normalizeJumpServerVersion reduces a tag or recorded version to the bare
// release ("v4.10.0-ce" -> "4.10.0"), so the config file, image tags and
// const.py all agree on how one release is written.
func normalizeJumpServerVersion(version string) string {
	version = strings.TrimPrefix(strings.TrimSpace(version), "v")
	return jumpserverEditionSuffix.ReplaceAllString(version, "")
}

func isJumpServerRelease(version string) bool {
	return jumpserverReleaseRegex.MatchString(version)
}

// JumpServerCheck detects the installed JumpServer version and records updates.
// It reads the version the installer recorded in config.txt, and when that is
// missing or a floating tag like "latest", asks the running container which
// release it actually is.
func JumpServerCheck() {
	// Case 1: the installer writes CURRENT_VERSION on every install and upgrade.
	// This is what `jmsctl version` reports; reading the file directly avoids
	// executing the installer's shell scripts from a monitoring run.
	configured := jumpserverConfiguredVersion()
	if version := normalizeJumpServerVersion(configured); isJumpServerRelease(version) {
		recordJumpServerVersion(version)
		return
	}
	if configured != "" {
		log.Debug().Str("current_version", configured).Msg("JumpServer CURRENT_VERSION is not a release; resolving it from the running container")
	}

	// Case 2: ask the running core or all-in-one container.
	if version := jumpserverContainerVersion(); version != "" {
		recordJumpServerVersion(version)
		return
	}

	if configured != "" {
		// Installed, but on a floating tag that could not be resolved. Recording
		// the tag would announce an upgrade to "latest", so keep the stored
		// version until the real one can be read.
		addToVersionErrors(fmt.Errorf("JumpServer is configured as %q and its running version could not be read from the container", configured))
		return
	}

	log.Debug().Msg("JumpServer version not detected; skipping")
	addToNotInstalled("JumpServer")
}

// jumpserverConfiguredVersion returns CURRENT_VERSION from config.txt as
// written, or "" when the file or the key is absent.
func jumpserverConfiguredVersion() string {
	path := jumpserverConfigPath()
	content, err := os.ReadFile(path)
	if err != nil {
		return ""
	}

	// Last match wins, matching get_config()'s own loop: it keeps assigning
	// as it reads, so a duplicated key resolves to the final occurrence.
	matches := jumpserverVersionRegex.FindAllStringSubmatch(string(content), -1)
	if len(matches) == 0 {
		log.Debug().Str("path", path).Msg("No CURRENT_VERSION in JumpServer config; will try docker fallback")
		return ""
	}

	return strings.TrimSpace(matches[len(matches)-1][1])
}

// jumpserverContainerVersion returns the release a running JumpServer container
// was built from: its image tag when that names a release, otherwise the
// VERSION stamped into its const.py. It returns "" when neither is available.
func jumpserverContainerVersion() string {
	for _, c := range runningContainers() {
		m := jumpserverImageRegex.FindStringSubmatch(c.Image)
		if m == nil {
			continue
		}

		if version := normalizeJumpServerVersion(m[1]); isJumpServerRelease(version) {
			return version
		}

		if version := normalizeJumpServerVersion(jumpserverBuildVersion(c.ID)); isJumpServerRelease(version) {
			return version
		}
	}

	return ""
}

// jumpserverBuildVersion reads the VERSION stamped into a container's const.py.
// docker cp streams the file as a tar archive and, unlike docker exec, runs
// nothing inside the container.
func jumpserverBuildVersion(containerID string) string {
	out, err := exec.Command("docker", "cp", containerID+":"+jumpserverConstPath, "-").Output()
	if err != nil {
		log.Debug().Err(err).Str("container", containerID).Msg("Could not read JumpServer const.py from container")
		return ""
	}

	return parseJumpServerConstArchive(out)
}

// parseJumpServerConstArchive extracts VERSION from the single-file tar archive
// that `docker cp <container>:<file> -` produces.
func parseJumpServerConstArchive(archive []byte) string {
	tr := tar.NewReader(bytes.NewReader(archive))
	if _, err := tr.Next(); err != nil {
		return ""
	}

	content, err := io.ReadAll(io.LimitReader(tr, 64<<10))
	if err != nil {
		return ""
	}

	m := jumpserverConstVersionRegex.FindSubmatch(content)
	if m == nil {
		return ""
	}

	return string(m[1])
}

// recordJumpServerVersion records version, first replacing a stored value that
// is not a real predecessor of it, so that no upgrade news goes out for it.
func recordJumpServerVersion(version string) {
	if old := GatherVersion("jumpserver"); jumpserverStaleBaseline(old, version) {
		log.Debug().Str("old_version", old).Str("new_version", version).Msg("Replacing stale JumpServer version without announcing it")
		StoreVersion("jumpserver", version)
	}

	recordVersion("JumpServer", "jumpserver", version)
}

// jumpserverStaleBaseline reports whether the stored version old cannot be
// compared with version: a floating tag that earlier monokit releases recorded
// ("latest"), or the same release in the edition-suffixed form they stored
// ("5.2.1-ce"). Comparing against either would announce an upgrade that did not
// happen.
func jumpserverStaleBaseline(old, version string) bool {
	if old == "" || old == version {
		return false
	}

	normalized := normalizeJumpServerVersion(old)
	return !isJumpServerRelease(normalized) || normalized == version
}
