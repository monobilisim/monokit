package common

import (
	"bufio"
	"fmt"
	"io"
	"net/http"
	"regexp"
	"strings"
)

// Freexian's Extended LTS keeps patching Debian releases Debian itself has
// dropped. Its builds are distro packages in every respect, but OSV stops at
// the last Debian LTS advisory, so what Freexian fixed since comes from its
// own advisory list (ELA).

// eltsAptLabel is the Release file Label of the Extended LTS archive. The
// Origin, "Freexian", is not specific enough: only this archive is covered by
// the ELA list.
const eltsAptLabel = "Freexian-Extended-LTS"

// elaListURL is Freexian's advisory list; tests point it at a local server.
var elaListURL = "https://salsa.debian.org/freexian-team/extended-lts/security-tracker/-/raw/master/data/ELA/list"

var (
	elaHeaderRegex = regexp.MustCompile(`^\[[^\]]+\] ELA-\d+`)
	elaFixRegex    = regexp.MustCompile(`^\s+\[([^\]]+)\] - (\S+) (\d\S*)`)
)

// fetchELAFixes returns, for each CVE the Extended LTS advisories cover in a
// source package of a release, the package version that fixes it.
func fetchELAFixes(client *http.Client, release, source string) (map[string]string, error) {
	req, err := http.NewRequest("GET", elaListURL, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("User-Agent", "Monokit/1.0")
	resp, err := client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("ELA list returned %s", resp.Status)
	}
	return parseELAList(resp.Body, release, source)
}

// parseELAList reads the security tracker's advisory list format:
//
//	[17 Dec 2026] ELA-1944-1 php7.3 - security update
//		{CVE-2024-8928 CVE-2026-128988}
//		[buster] - php7.3 7.3.31-1~deb10u18
func parseELAList(r io.Reader, release, source string) (map[string]string, error) {
	fixes := make(map[string]string)
	advisories := 0
	var cves []string

	sc := bufio.NewScanner(r)
	sc.Buffer(nil, 1<<20) // some advisories list hundreds of CVEs on a line
	for sc.Scan() {
		line := sc.Text()
		if elaHeaderRegex.MatchString(line) {
			advisories++
			cves = nil
			continue
		}
		if strings.HasPrefix(strings.TrimSpace(line), "{") {
			cves = changelogCVERegex.FindAllString(line, -1)
			continue
		}
		m := elaFixRegex.FindStringSubmatch(line)
		if m == nil || m[1] != release || m[2] != source {
			continue
		}
		for _, id := range cves {
			// A follow-up advisory completes an earlier fix.
			if old, ok := fixes[id]; !ok || compareDebianVersions(m[3], old) > 0 {
				fixes[id] = m[3]
			}
		}
	}
	if err := sc.Err(); err != nil {
		return nil, err
	}
	if advisories == 0 {
		// E.g. an HTML page served with status 200: not "nothing to fix".
		return nil, fmt.Errorf("no advisories found in the ELA list")
	}
	return fixes, nil
}

// applyELAFixes merges the Extended LTS fixes into OSV's view of a package:
// CVEs the installed version already fixes are dropped, the others get the
// version fixing them.
func applyELAFixes(pkg *installedPackage, fixes map[string]string, fixable, unfixed []CVEItem) (newFixable, newUnfixed []CVEItem) {
	seen := make(map[string]bool)
	for _, item := range append(append([]CVEItem{}, fixable...), unfixed...) {
		seen[item.ID] = true
		item.URL = eltsCVEURL(item.ID)
		fixed, ok := fixes[item.ID]
		switch {
		case ok && compareDebianVersions(fixed, pkg.Version) <= 0:
			continue
		case ok:
			item.FixedVersion = fixed
		}
		if item.FixedVersion != "" {
			newFixable = append(newFixable, item)
		} else {
			newUnfixed = append(newUnfixed, item)
		}
	}
	for id, fixed := range fixes {
		if !seen[id] && compareDebianVersions(fixed, pkg.Version) > 0 {
			newFixable = append(newFixable, CVEItem{ID: id, Severity: "UNKNOWN", URL: eltsCVEURL(id), FixedVersion: fixed})
		}
	}
	sortCVEItems(newFixable)
	sortCVEItems(newUnfixed)
	return newFixable, newUnfixed
}

func eltsCVEURL(id string) string {
	return "https://deb.freexian.com/extended-lts/tracker/" + id
}

// compareDebianVersions orders package versions as dpkg does (deb-version(7)).
// compareVersions does not: it puts 1.14.2-2 after 1.14.2-2+deb10u1.
func compareDebianVersions(a, b string) int {
	epochA, upstreamA, revisionA := splitDebianVersion(a)
	epochB, upstreamB, revisionB := splitDebianVersion(b)
	if c := compareNumericToken(epochA, epochB); c != 0 {
		return c
	}
	if c := compareDebianPart(upstreamA, upstreamB); c != 0 {
		return c
	}
	return compareDebianPart(revisionA, revisionB)
}

func splitDebianVersion(v string) (epoch, upstream, revision string) {
	epoch, upstream, ok := strings.Cut(strings.TrimSpace(v), ":")
	if !ok {
		epoch, upstream = "0", epoch
	}
	revision = "0"
	if i := strings.LastIndexByte(upstream, '-'); i >= 0 {
		upstream, revision = upstream[:i], upstream[i+1:]
	}
	return epoch, upstream, revision
}

func isDigit(c byte) bool { return c >= '0' && c <= '9' }

// compareDebianPart alternates between comparing non-digits, where '~' sorts
// before the end and letters before other characters, and numbers.
func compareDebianPart(a, b string) int {
	order := func(s string) int {
		switch {
		case s == "" || isDigit(s[0]):
			return 0
		case s[0] == '~':
			return -1
		case s[0] >= 'a' && s[0] <= 'z' || s[0] >= 'A' && s[0] <= 'Z':
			return int(s[0])
		}
		return int(s[0]) + 256
	}
	digits := func(s string) (string, string) {
		i := 0
		for i < len(s) && isDigit(s[i]) {
			i++
		}
		if i == 0 {
			return "0", s
		}
		return s[:i], s[i:]
	}
	for a != "" || b != "" {
		for a != "" && !isDigit(a[0]) || b != "" && !isDigit(b[0]) {
			if d := order(a) - order(b); d != 0 {
				if d < 0 {
					return -1
				}
				return 1
			}
			a, b = a[1:], b[1:]
		}
		var numA, numB string
		numA, a = digits(a)
		numB, b = digits(b)
		if c := compareNumericToken(numA, numB); c != 0 {
			return c
		}
	}
	return 0
}
