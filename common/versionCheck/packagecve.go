package common

import (
	"bufio"
	"compress/gzip"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"sync"

	"github.com/rs/zerolog/log"
)

// Distributions backport security fixes without moving the upstream version:
// Debian's haproxy 3.0.11-1+deb13u5 carries fixes released upstream in 3.0.33,
// and RHEL clones do the same. NVD only knows upstream versions, so:
//
//   - a package the distribution built is judged on the distribution's own
//     advisories (OSV), which also know which CVEs never affected its build;
//   - a Debian package on a host using Freexian's Extended LTS archive is
//     judged on Freexian's advisories as well, see elts.go;
//   - a package from a third-party repository (sury, remi, pgdg, ...) ships
//     the upstream version, so NVD applies, minus the CVEs its changelog
//     records as fixed;
//   - a container, tarball or source install has no package; NVD applies.

// installedPackage is the package an app was detected from.
type installedPackage struct {
	Name    string // binary package
	Source  string // source package; OSV keys distro advisories on it
	Version string // full version as the package manager reports it
	// Ecosystem is the OSV ecosystem (e.g. Debian:13, Rocky Linux:9) when the
	// distribution built the package, "" otherwise.
	Ecosystem string
	// ELTSRelease is the Debian codename (e.g. buster) when Freexian's
	// Extended LTS archive maintains the package on this host, "" otherwise.
	ELTSRelease string
	// FixedCVEs holds the CVE IDs the changelog of a non-distro package
	// records as fixed.
	FixedCVEs map[string]bool
}

// lookupPackage is a variable so tests can stand in for the host's package
// manager.
var lookupPackage = findPackage

// findPackage returns the package an app was detected from, or nil. A package
// counts only when it carries the detected upstream version, so a stray host
// package never speaks for a container.
func findPackage(appName, productSlug, detectedVersion string) *installedPackage {
	want := normalizeVersionForCPE(normalizeVersionForEOL(productSlug, detectedVersion))
	if want == "" {
		return nil
	}
	for _, candidate := range appBinaryCandidates(appName) {
		for _, path := range candidatePaths(candidate) {
			if pkg := dpkgPackage(path, want); pkg != nil {
				return pkg
			}
			if pkg := rpmPackage(path, want); pkg != nil {
				return pkg
			}
		}
	}
	return nil
}

func dpkgPackage(path, wantUpstream string) *installedPackage {
	out, err := exec.Command("dpkg-query", "-S", path).Output()
	if err != nil {
		return nil
	}
	var name string
	for _, line := range strings.Split(string(out), "\n") {
		if pkgs, _, ok := strings.Cut(line, ": "); ok && !strings.HasPrefix(line, "diversion by") {
			first, _, _ := strings.Cut(pkgs, ",")
			name = strings.TrimSpace(first)
			break
		}
	}
	if name == "" {
		return nil
	}

	out, err = exec.Command("dpkg-query", "-W", "-f", "${source:Package}\t${source:Version}", name).Output()
	if err != nil {
		return nil
	}
	source, version, _ := strings.Cut(strings.TrimSpace(string(out)), "\t")
	if !sameUpstream(version, wantUpstream) {
		return nil
	}

	pkg := &installedPackage{Name: name, Source: source, Version: version}
	if d := hostDistro(); d.AptOrigin != "" {
		if policy, err := aptCache("policy", name); err == nil && pkg.setDistro(d, policy, aptOrigins()) {
			return pkg
		}
	}
	pkg.FixedCVEs = dpkgChangelogCVEs(name)
	return pkg
}

// setDistro marks the package as built by the distribution, going by apt-cache
// policy's output for it, and reports whether it was. Freexian's Extended LTS
// builds count as Debian's. A package still at Debian's last build is under
// Extended LTS too once the host uses that archive: the next fix comes from it.
func (pkg *installedPackage) setDistro(d distro, policy string, origins map[string]string) bool {
	elts := d.AptOrigin == "Debian" && d.Codename != "" && hasOrigin(origins, eltsAptLabel)
	if !aptFromOrigin(policy, origins, d.AptOrigin) && !(elts && aptFromOrigin(policy, origins, eltsAptLabel)) {
		return false
	}
	pkg.Ecosystem = d.Ecosystem
	if elts {
		pkg.ELTSRelease = d.Codename
	}
	return true
}

func hasOrigin(origins map[string]string, origin string) bool {
	for _, o := range origins {
		if o == origin {
			return true
		}
	}
	return false
}

func rpmPackage(path, wantUpstream string) *installedPackage {
	out, err := exec.Command("rpm", "-qf", "--qf", `%{NAME}\t%|EPOCH?{%{EPOCH}:}:{}|%{VERSION}-%{RELEASE}\t%{SOURCERPM}\t%{VENDOR}\n`, path).Output()
	if err != nil {
		return nil
	}
	line, _, _ := strings.Cut(string(out), "\n")
	f := strings.SplitN(line, "\t", 4)
	if len(f) != 4 || !sameUpstream(f[1], wantUpstream) {
		return nil
	}

	pkg := &installedPackage{Name: f[0], Source: rpmSourceName(f[2]), Version: f[1]}
	if d := hostDistro(); d.RPMVendor != "" && strings.HasPrefix(f[3], d.RPMVendor) {
		pkg.Ecosystem = d.Ecosystem
		return pkg
	}
	if out, err := exec.Command("rpm", "-q", "--changelog", pkg.Name).Output(); err == nil {
		pkg.FixedCVEs = scanCVEs(strings.NewReader(string(out)))
	}
	return pkg
}

// rpmSourceName extracts the name from a source RPM file name:
// "haproxy-2.8.14-4.el9_9.1.src.rpm" -> "haproxy".
func rpmSourceName(srpm string) string {
	s := strings.TrimSuffix(srpm, ".src.rpm")
	for range 2 {
		if i := strings.LastIndexByte(s, '-'); i > 0 {
			s = s[:i]
		}
	}
	return s
}

var changelogCVERegex = regexp.MustCompile(`CVE-\d{4}-\d{4,}`)

func scanCVEs(r io.Reader) map[string]bool {
	fixed := make(map[string]bool)
	sc := bufio.NewScanner(r)
	for sc.Scan() {
		for _, id := range changelogCVERegex.FindAllString(sc.Text(), -1) {
			fixed[id] = true
		}
	}
	return fixed
}

func dpkgChangelogCVEs(name string) map[string]bool {
	// /usr/share/doc/<pkg> is often a symlink to the source package's doc dir.
	docDir := filepath.Join("/usr/share/doc", strings.SplitN(name, ":", 2)[0])
	if f, err := os.Open(filepath.Join(docDir, "changelog.Debian.gz")); err == nil {
		defer f.Close()
		gz, err := gzip.NewReader(f)
		if err != nil {
			return nil
		}
		return scanCVEs(gz)
	}
	if f, err := os.Open(filepath.Join(docDir, "changelog.Debian")); err == nil {
		defer f.Close()
		return scanCVEs(f)
	}
	return nil
}

// sameUpstream reports whether a package version carries the detected upstream
// version. The package may be more precise than the binary reports: Ubuntu's
// mysql-server 8.4.13.1-0ubuntu0.26.04.1 ships a mysqld that says 8.4.13.
func sameUpstream(pkgVersion, detected string) bool {
	up := upstreamOf(pkgVersion)
	return up == detected || strings.HasPrefix(up, detected+".")
}

// upstreamOf strips the epoch and packaging revision from a package version:
// "5:7.0.15-1~deb12u4" -> "7.0.15".
func upstreamOf(version string) string {
	version = strings.TrimSpace(version)
	if _, v, ok := strings.Cut(version, ":"); ok {
		version = v
	}
	return normalizeVersionForCPE(version)
}

// fetchAppCVEs returns the NVD CVEs for an app's upstream version, minus those
// its package already fixes.
func fetchAppCVEs(client *http.Client, pkg *installedPackage, productSlug, normalizedVersion string) CVEResult {
	res := fetchCVEsForProduct(client, productSlug, normalizedVersion)
	if pkg == nil {
		return res
	}
	return withoutFixedCVEs(res, pkg.FixedCVEs)
}

// withoutFixedCVEs drops the CVEs the installed package already fixes.
func withoutFixedCVEs(res CVEResult, fixed map[string]bool) CVEResult {
	if len(fixed) == 0 || len(res.Items) == 0 {
		return res
	}
	kept := res.Items[:0:0]
	for _, item := range res.Items {
		if !fixed[item.ID] {
			kept = append(kept, item)
		}
	}
	res.Total -= len(res.Items) - len(kept)
	res.Items = kept
	if res.Total < len(kept) {
		res.Total = len(kept)
	}
	return res
}

// distro is this host's OSV ecosystem with the apt Origin or RPM Vendor its
// own packages carry; all empty when OSV has no data for the release.
type distro struct {
	Ecosystem string
	AptOrigin string
	RPMVendor string
	Codename  string // Debian only
}

var hostDistro = sync.OnceValue(func() distro {
	f, err := os.Open("/etc/os-release")
	if err != nil {
		return distro{}
	}
	defer f.Close()
	vals := make(map[string]string)
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		if k, v, ok := strings.Cut(sc.Text(), "="); ok {
			vals[k] = strings.Trim(v, `"'`)
		}
	}
	return distroFor(vals["ID"], vals["VERSION_ID"], vals["VERSION"])
})

// debianCodenameRegex matches the codename in os-release's VERSION,
// "10 (buster)".
var debianCodenameRegex = regexp.MustCompile(`\((\w+)\)`)

func distroFor(id, versionID, version string) distro {
	if versionID == "" {
		return distro{} // Debian testing/sid
	}
	major, _, _ := strings.Cut(versionID, ".")
	switch id {
	case "debian":
		d := distro{Ecosystem: "Debian:" + versionID, AptOrigin: "Debian"}
		if m := debianCodenameRegex.FindStringSubmatch(version); m != nil {
			d.Codename = m[1]
		}
		return d
	case "ubuntu":
		if strings.Contains(version, "LTS") {
			return distro{Ecosystem: "Ubuntu:" + versionID + ":LTS", AptOrigin: "Ubuntu"}
		}
		return distro{Ecosystem: "Ubuntu:" + versionID, AptOrigin: "Ubuntu"}
	case "rocky":
		return distro{Ecosystem: "Rocky Linux:" + major, RPMVendor: "Rocky Enterprise Software Foundation"}
	case "almalinux":
		return distro{Ecosystem: "AlmaLinux:" + major, RPMVendor: "AlmaLinux"}
	}
	return distro{}
}

func aptCache(args ...string) (string, error) {
	cmd := exec.Command("apt-cache", args...)
	cmd.Env = append(os.Environ(), "LC_ALL=C")
	out, err := cmd.Output()
	return string(out), err
}

// aptOrigins maps each apt package index, keyed as apt-cache prints it, to
// the Origin of its Release file, or to eltsAptLabel for Freexian's Extended
// LTS archive. apt-cache policy without arguments lists
// them:
//
//	500 http://deb.debian.org/debian-security trixie-security/main amd64 Packages
//	    release v=13,o=Debian,a=stable-security,n=trixie-security,l=Debian-Security,c=main,b=amd64
var aptOrigins = sync.OnceValue(func() map[string]string {
	out, err := aptCache("policy")
	if err != nil {
		log.Debug().Err(err).Msg("apt-cache policy failed")
		return nil
	}
	return parseAptOrigins(out)
})

func parseAptOrigins(out string) map[string]string {
	origins := make(map[string]string)
	var current string
	for _, line := range strings.Split(out, "\n") {
		trimmed := strings.TrimSpace(line)
		if rest, ok := strings.CutPrefix(trimmed, "release "); ok {
			for _, kv := range strings.Split(rest, ",") {
				if o, ok := strings.CutPrefix(kv, "o="); ok && current != "" {
					origins[current] = o
				}
				if kv == "l="+eltsAptLabel && current != "" {
					origins[current] = eltsAptLabel
					break
				}
			}
			continue
		}
		if fields := strings.Fields(trimmed); len(fields) >= 2 && isAptPriority(fields[0]) {
			current = strings.Join(fields[1:], " ")
		} else {
			current = ""
		}
	}
	return origins
}

func isAptPriority(s string) bool {
	s = strings.TrimPrefix(s, "-")
	if s == "" {
		return false
	}
	for _, r := range s {
		if r < '0' || r > '9' {
			return false
		}
	}
	return true
}

// aptFromOrigin reports whether the installed version of a package (apt-cache
// policy <pkg> output) comes from the archive with the given origin. Once the
// archive publishes a newer build, the installed one drops out of its index
// and is listed only under /var/lib/dpkg/status; it then counts as the
// archive's when the pending candidate comes from it, which is exactly when a
// security update waits to be installed.
func aptFromOrigin(policy string, origins map[string]string, origin string) bool {
	var installed, candidate, current string
	sources := make(map[string][]string)

	for _, line := range strings.Split(policy, "\n") {
		trimmed := strings.TrimSpace(line)
		if v, ok := strings.CutPrefix(trimmed, "Candidate:"); ok {
			candidate = strings.TrimSpace(v)
			continue
		}
		fields := strings.Fields(trimmed)
		switch {
		case len(fields) == 3 && fields[0] == "***":
			current = fields[1]
			installed = current
		case len(fields) == 2 && isAptPriority(fields[1]) && !isAptPriority(fields[0]):
			current = fields[0]
		case len(fields) >= 2 && isAptPriority(fields[0]) && current != "":
			sources[current] = append(sources[current], strings.Join(fields[1:], " "))
		}
	}

	fromOrigin := func(version string) bool {
		for _, src := range sources[version] {
			if origins[src] == origin {
				return true
			}
		}
		return false
	}

	if installed == "" {
		return false
	}
	if fromOrigin(installed) {
		return true
	}
	for _, src := range sources[installed] {
		if !strings.HasPrefix(src, "/") {
			return false // still in another archive's index: that one built it
		}
	}
	return candidate != installed && fromOrigin(candidate)
}

// appBinaryCandidates lists, per app, the files its detector reads the version
// from.
func appBinaryCandidates(appName string) []string {
	if p, ok := strings.CutPrefix(appName, "Java ("); ok {
		return []string{strings.TrimSuffix(p, ")")}
	}
	switch appName {
	case "PostgreSQL":
		return append([]string{"postgres"}, pgBinaryGlobs...)
	case "MySQL":
		return []string{"mysqld"}
	case "MariaDB":
		return []string{"mariadbd", "mysqld"}
	case "MongoDB":
		return []string{"mongod"}
	case "Redis":
		return []string{"redis-server"}
	case "Caddy":
		return []string{"caddy"}
	case "Nginx":
		return []string{"nginx"}
	case "HAProxy":
		return []string{"haproxy"}
	case "Docker Engine":
		return []string{"dockerd"}
	case "Docker Client":
		return []string{"docker"}
	case "RabbitMQ":
		return []string{"rabbitmq-server", "rabbitmqctl"}
	case "Zabbix":
		return []string{"zabbix_server"}
	case "Jenkins":
		return []string{"jenkins"}
	case "Prometheus":
		return []string{"prometheus"}
	case "Vault":
		return []string{"vault"}
	case "Garage":
		return []string{"garage"}
	case "Consul":
		return []string{"consul"}
	case "Grafana":
		return []string{"grafana", "grafana-server"}
	case "OpenSearch":
		return opensearchLibPaths
	case "PHP":
		return []string{"php", "php-fpm"}
	case "Java":
		return []string{"java"}
	}
	return nil
}

// candidatePaths expands a candidate into the paths a package manager may have
// recorded: a bare name is looked up on PATH, anything else is globbed. Both
// the path and its symlink target are returned, since /usr/bin/php is an
// alternatives link while the package owns /usr/bin/php8.2.
func candidatePaths(candidate string) []string {
	var found []string
	if strings.Contains(candidate, "/") {
		found, _ = filepath.Glob(candidate)
	} else if p, err := exec.LookPath(candidate); err == nil {
		found = []string{p}
	}

	var paths []string
	for _, p := range found {
		paths = append(paths, p)
		if r, err := filepath.EvalSymlinks(p); err == nil && r != p {
			paths = append(paths, r)
		}
	}
	return paths
}
