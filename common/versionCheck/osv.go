package common

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"sort"
	"strings"
	"time"

	monocommon "github.com/monobilisim/monokit/common"
	"github.com/monobilisim/monokit/common/healthdb"
	issues "github.com/monobilisim/monokit/common/redmine/issues"
	"github.com/rs/zerolog/log"
)

// checkDistroPackage alarms and opens a Redmine issue once per package version
// that fixes CVEs affecting the installed one, and closes the issue when no
// published fix is missing any more. CVEs the distribution has not fixed yet
// are listed in the issue but never open one: there is nothing to install.
func checkDistroPackage(client *http.Client, app AppVersion, productSlug, key string, pkg *installedPackage) {
	unlock, err := healthdb.Lock("cve_alarm", key, eolLockTimeout)
	if err != nil {
		if errors.Is(err, healthdb.ErrLockTimeout) {
			log.Warn().Str("app", app.Name).Msg("Another monokit process is still checking this package; skipping this run")
			return
		}
		log.Error().Err(err).Str("app", app.Name).Msg("Failed to take CVE alarm lock; continuing without it")
		unlock = func() {}
	}
	defer unlock()

	jsonStr, _, _, found, err := healthdb.GetJSON("cve_alarm", key)
	if err != nil {
		log.Error().Err(err).Str("app", app.Name).Msg("Failed to read CVE alarm state; skipping this run")
		return
	}
	var state struct {
		PackageVersion  string    `json:"package_version"`
		NotifiedVersion string    `json:"notified_version"`
		LastCheckTime   time.Time `json:"last_check_time"`
	}
	if found && jsonStr != "" {
		json.Unmarshal([]byte(jsonStr), &state)
	}
	if state.PackageVersion == pkg.Version && time.Since(state.LastCheckTime) < 24*time.Hour {
		return
	}

	fixable, unfixed, err := fetchDistroCVEs(ensureNVDClient(client), pkg)
	if err == nil && pkg.ELTSRelease != "" {
		var fixes map[string]string
		if fixes, err = fetchELAFixes(ensureNVDClient(client), pkg.ELTSRelease, pkg.Source); err == nil {
			fixable, unfixed = applyELAFixes(pkg, fixes, fixable, unfixed)
		}
	}
	if err != nil {
		// Unknown is not "nothing to fix": leave the state for the next run.
		log.Warn().Err(err).Str("app", app.Name).Str("package", pkg.Source).Msg("Failed to query distro advisories")
		return
	}
	log.Debug().Str("app", app.Name).Str("package", pkg.Source).Str("version", pkg.Version).Str("ecosystem", pkg.Ecosystem).
		Int("fixable", len(fixable)).Int("unfixed", len(unfixed)).Msg("Checked distro advisories")

	identifier := monocommon.Config.Identifier
	issueService := "cve_" + key
	if len(fixable) == 0 {
		issues.CheckUp(issueService, fmt.Sprintf("%s için %s paketinde (`%s %s`) kurulmamış güvenlik güncellemesi kalmadı, kapatılıyor.", identifier, app.Name, pkg.Name, pkg.Version))
		state.NotifiedVersion = ""
	} else {
		target := fixable[0].FixedVersion
		for _, item := range fixable[1:] {
			if compareVersions(item.FixedVersion, target) > 0 {
				target = item.FixedVersion
			}
		}
		if state.NotifiedVersion != target {
			scoreFromNVD(client, productSlug, pkg, fixable, unfixed)
			res := CVEResult{Items: fixable, Total: len(fixable)}
			msg := fmt.Sprintf("[versionCheck - %s] [:warning:] Security update available: %s package %s %s -> %s (%s)", identifier, app.Name, pkg.Name, pkg.Version, target, pkg.Ecosystem)
			msg += "\n" + formatCVEAlarmSection(res, VersionCheckConfig.CVE.MaxItems)
			if len(unfixed) > 0 {
				msg += fmt.Sprintf("\n%d more CVE(s) have no fix in %s yet.", len(unfixed), pkg.Ecosystem)
			}
			issues.CheckDown(issueService,
				formatCVERedmineSubject(identifier, app.Name, pkg.Version, target, len(fixable)),
				formatDistroCVERedmineDescription(identifier, app.Name, pkg, target, fixable, unfixed),
				true, 0)
			if id := issues.Show(issueService); id != "" {
				msg += "\n\nRedmine Issue: " + monocommon.GetRedmineDisplayUrl() + "/issues/" + id
			}
			log.Info().Str("app", app.Name).Str("package", pkg.Name).Str("target", target).Int("cves", len(fixable)).Msg("Distro security update available, sending alarm")
			monocommon.Alarm(msg, "", "", false)
			state.NotifiedVersion = target
		}
	}

	state.PackageVersion = pkg.Version
	state.LastCheckTime = time.Now()
	b, _ := json.Marshal(state)
	if err := healthdb.PutJSON("cve_alarm", key, string(b), nil, time.Now()); err != nil {
		log.Error().Err(err).Str("app", app.Name).Msg("Failed to save CVE alarm state")
	}
}

// scoreFromNVD fills in scores the distro advisories lack (e.g. CVSS v4-only
// records) from NVD's entries for the upstream version.
func scoreFromNVD(client *http.Client, productSlug string, pkg *installedPackage, lists ...[]CVEItem) {
	missing := false
	for _, items := range lists {
		for _, item := range items {
			if item.Score == 0 {
				missing = true
			}
		}
	}
	if !missing {
		return
	}
	nvd := make(map[string]CVEItem)
	for _, item := range fetchCVEsForProduct(client, productSlug, upstreamOf(pkg.Version)).Items {
		nvd[item.ID] = item
	}
	for _, items := range lists {
		for i := range items {
			if n, ok := nvd[items[i].ID]; ok && items[i].Score == 0 {
				items[i].Score, items[i].Severity = n.Score, n.Severity
			}
		}
		sortCVEItems(items)
	}
}

// osvAPIBase is the OSV API root; tests point it at a local server.
var osvAPIBase = "https://api.osv.dev/v1"

type osvQuery struct {
	Package struct {
		Name      string `json:"name"`
		Ecosystem string `json:"ecosystem"`
	} `json:"package"`
	Version   string `json:"version"`
	PageToken string `json:"page_token,omitempty"`
}

type osvVuln struct {
	ID       string   `json:"id"`
	Aliases  []string `json:"aliases"`
	Related  []string `json:"related"`
	Upstream []string `json:"upstream"`
	Severity []struct {
		Type  string `json:"type"`
		Score string `json:"score"`
	} `json:"severity"`
	Affected []struct {
		Package struct {
			Name      string `json:"name"`
			Ecosystem string `json:"ecosystem"`
		} `json:"package"`
		Ranges []struct {
			Type   string              `json:"type"`
			Events []map[string]string `json:"events"`
		} `json:"ranges"`
		EcosystemSpecific struct {
			Urgency string `json:"urgency"`
		} `json:"ecosystem_specific"`
	} `json:"affected"`
}

// fetchDistroCVEs returns the CVEs the distribution's advisories list for the
// installed package version, split into those a newer package fixes and those
// the distribution has not fixed yet. OSV only returns advisories affecting
// the given version, so backported fixes and CVEs the distribution found not
// to affect its build never show up.
func fetchDistroCVEs(client *http.Client, pkg *installedPackage) (fixable, unfixed []CVEItem, err error) {
	byID := make(map[string]CVEItem)
	q := osvQuery{Version: pkg.Version}
	q.Package.Name = pkg.Source
	q.Package.Ecosystem = pkg.Ecosystem

	for {
		body, _ := json.Marshal(q)
		resp, err := client.Post(osvAPIBase+"/query", "application/json", bytes.NewReader(body))
		if err != nil {
			return nil, nil, err
		}
		data, err := io.ReadAll(resp.Body)
		resp.Body.Close()
		if err != nil {
			return nil, nil, err
		}
		if resp.StatusCode != http.StatusOK {
			return nil, nil, fmt.Errorf("OSV API returned %d", resp.StatusCode)
		}
		var parsed struct {
			Vulns         []osvVuln `json:"vulns"`
			NextPageToken string    `json:"next_page_token"`
		}
		if err := json.Unmarshal(data, &parsed); err != nil {
			return nil, nil, err
		}

		for _, v := range parsed.Vulns {
			fixed, urgency := osvFixedVersion(v, pkg)
			score, severity := osvSeverity(v, urgency)
			for _, id := range osvCVEIDs(v) {
				item := byID[id]
				item.ID = id
				item.URL = distroCVEURL(pkg.Ecosystem, id)
				if score > item.Score || item.Severity == "" || item.Severity == "UNKNOWN" && severity != "UNKNOWN" {
					item.Score, item.Severity = score, severity
				}
				if fixed != "" && (item.FixedVersion == "" || compareVersions(fixed, item.FixedVersion) > 0) {
					item.FixedVersion = fixed
				}
				byID[id] = item
			}
		}

		if parsed.NextPageToken == "" {
			break
		}
		q.PageToken = parsed.NextPageToken
	}

	for _, item := range byID {
		if item.FixedVersion != "" {
			fixable = append(fixable, item)
		} else {
			unfixed = append(unfixed, item)
		}
	}
	sortCVEItems(fixable)
	sortCVEItems(unfixed)
	return fixable, unfixed, nil
}

func sortCVEItems(items []CVEItem) {
	sort.Slice(items, func(i, j int) bool {
		if items[i].Score != items[j].Score {
			return items[i].Score > items[j].Score
		}
		return items[i].ID > items[j].ID
	})
}

// osvCVEIDs returns the CVE IDs an advisory covers. Debian and Ubuntu publish
// one record per CVE (DEBIAN-CVE-..., UBUNTU-CVE-...) next to DSA/USN records
// bundling several; Rocky and Alma publish only bundles (RLSA, ALSA). Keying
// on the CVE ID merges them.
func osvCVEIDs(v osvVuln) []string {
	if i := strings.Index(v.ID, "CVE-"); i >= 0 {
		return []string{v.ID[i:]}
	}
	seen := make(map[string]bool)
	var ids []string
	for _, list := range [][]string{v.Upstream, v.Aliases, v.Related} {
		for _, id := range list {
			if strings.HasPrefix(id, "CVE-") && !seen[id] {
				seen[id] = true
				ids = append(ids, id)
			}
		}
	}
	if len(ids) == 0 {
		return []string{v.ID}
	}
	return ids
}

// osvFixedVersion returns the package version that fixes v for this package
// ("" when no fix is published) and the distribution's urgency rating.
func osvFixedVersion(v osvVuln, pkg *installedPackage) (fixed, urgency string) {
	for _, a := range v.Affected {
		if a.Package.Ecosystem != pkg.Ecosystem || a.Package.Name != pkg.Source {
			continue
		}
		urgency = a.EcosystemSpecific.Urgency
		for _, r := range a.Ranges {
			if r.Type != "ECOSYSTEM" {
				continue
			}
			for _, e := range r.Events {
				f := e["fixed"]
				if f == "" {
					continue
				}
				f = strings.TrimPrefix(f, "0:") // RPM ecosystems spell out the zero epoch
				if fixed == "" || compareVersions(f, fixed) > 0 {
					fixed = f
				}
			}
		}
	}
	return fixed, urgency
}

func distroCVEURL(ecosystem, id string) string {
	switch {
	case strings.HasPrefix(ecosystem, "Debian:"):
		return "https://security-tracker.debian.org/tracker/" + id
	case strings.HasPrefix(ecosystem, "Ubuntu:"):
		return "https://ubuntu.com/security/" + id
	case strings.HasPrefix(id, "CVE-"):
		return "https://nvd.nist.gov/vuln/detail/" + id
	}
	return "https://osv.dev/vulnerability/" + id
}

// osvSeverity scores an advisory from its CVSS v3 vector, falling back to the
// distribution's own rating (Ubuntu priority, Debian urgency).
func osvSeverity(v osvVuln, urgency string) (float64, string) {
	for _, s := range v.Severity {
		if s.Type == "CVSS_V3" {
			if score, ok := cvss3BaseScore(s.Score); ok {
				return score, severityFromScore(score)
			}
		}
	}
	for _, s := range v.Severity {
		if s.Type == "Ubuntu" {
			urgency = s.Score
		}
	}
	switch strings.TrimRight(strings.ToLower(urgency), "*") {
	case "critical":
		return 0, "CRITICAL"
	case "high":
		return 0, "HIGH"
	case "medium":
		return 0, "MEDIUM"
	case "low", "negligible", "unimportant":
		return 0, "LOW"
	}
	return 0, "UNKNOWN"
}

// cvss3BaseScore computes the CVSS v3.0/v3.1 base score of a vector string,
// following the v3.1 specification (section 7).
func cvss3BaseScore(vector string) (float64, bool) {
	parts := strings.Split(vector, "/")
	if len(parts) < 9 || !strings.HasPrefix(parts[0], "CVSS:3.") {
		return 0, false
	}
	m := make(map[string]string, len(parts))
	for _, p := range parts[1:] {
		if k, v, ok := strings.Cut(p, ":"); ok {
			m[k] = v
		}
	}

	weights := map[string]map[string]float64{
		"AV": {"N": 0.85, "A": 0.62, "L": 0.55, "P": 0.2},
		"AC": {"L": 0.77, "H": 0.44},
		"UI": {"N": 0.85, "R": 0.62},
		"C":  {"H": 0.56, "L": 0.22, "N": 0},
		"I":  {"H": 0.56, "L": 0.22, "N": 0},
		"A":  {"H": 0.56, "L": 0.22, "N": 0},
	}
	w := make(map[string]float64, 6)
	for k, table := range weights {
		val, ok := table[m[k]]
		if !ok {
			return 0, false
		}
		w[k] = val
	}
	changed := m["S"] == "C"
	if !changed && m["S"] != "U" {
		return 0, false
	}
	var pr float64
	switch m["PR"] {
	case "N":
		pr = 0.85
	case "L":
		pr = 0.62
		if changed {
			pr = 0.68
		}
	case "H":
		pr = 0.27
		if changed {
			pr = 0.5
		}
	default:
		return 0, false
	}

	iss := 1 - (1-w["C"])*(1-w["I"])*(1-w["A"])
	impact := 6.42 * iss
	if changed {
		impact = 7.52*(iss-0.029) - 3.25*math.Pow(iss-0.02, 15)
	}
	if impact <= 0 {
		return 0, true
	}
	exploitability := 8.22 * w["AV"] * w["AC"] * pr * w["UI"]
	if changed {
		return cvssRoundUp(math.Min(1.08*(impact+exploitability), 10)), true
	}
	return cvssRoundUp(math.Min(impact+exploitability, 10)), true
}

// cvssRoundUp is the Roundup function of CVSS v3.1 Appendix A.
func cvssRoundUp(x float64) float64 {
	i := int64(math.Round(x * 100000))
	if i%10000 == 0 {
		return float64(i) / 100000
	}
	return float64(i/10000+1) / 10
}
