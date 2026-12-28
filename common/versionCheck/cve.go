package common

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"regexp"
	"runtime"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/rs/zerolog/log"
)

// nvdAPIBase is the NVD CVE API v2 root; tests point it at a local server.
var nvdAPIBase = "https://services.nvd.nist.gov/rest/json/cves/2.0"

const (
	defaultMaxCVEItems = 5
	nvdRequestTimeout  = 15 * time.Second
	// nvdPageSize is the most results NVD returns per request.
	nvdPageSize = 2000
	// nvdMaxPages bounds the requests for one CPE. An unpatched Windows
	// Server matches about 5000 CVEs, three pages.
	nvdMaxPages = 10
	// maxRedmineCVERows caps the CVE table of a Redmine issue; the alarm and
	// the issue still give the full count.
	maxRedmineCVERows = 100
)

var (
	nvdThrottleMu  sync.Mutex
	nvdLastRequest time.Time
	// nvdSpacing is the pause between two NVD requests: NVD allows 5 requests
	// in a rolling 30 seconds without an API key and 50 with one. Tests set
	// it to zero.
	nvdSpacing = func(withKey bool) time.Duration {
		if withKey {
			return 700 * time.Millisecond
		}
		return 6500 * time.Millisecond
	}
)

// nvdWait spaces the NVD requests of this process out, so a run that checks
// several apps stays inside the rate limit instead of getting 403s.
func nvdWait(withKey bool) {
	nvdThrottleMu.Lock()
	defer nvdThrottleMu.Unlock()
	if wait := time.Until(nvdLastRequest.Add(nvdSpacing(withKey))); wait > 0 {
		time.Sleep(wait)
	}
	nvdLastRequest = time.Now()
}

// cveProductCPEMap maps endoflife.date product slugs to NVD CPE vendor:product pairs.
var cveProductCPEMap = map[string][]string{
	"proxmox-ve":            {"proxmox:proxmox_virtual_environment"},
	"proxmox-mail-gateway":  {"proxmox:mail_gateway"},
	"proxmox-backup-server": {"proxmox:proxmox_backup_server"},
	"postgresql":            {"postgresql:postgresql"},
	"mysql":                 {"oracle:mysql"},
	"mariadb":               {"mariadb:mariadb"},
	"mongodb":               {"mongodb:mongodb"},
	"redis":                 {"redis:redis"},
	"caddy":                 {"caddyserver:caddy"},
	"nginx":                 {"f5:nginx", "nginx:nginx"},
	"haproxy":               {"haproxy:haproxy"},
	"docker-engine":         {"docker:docker"},
	"rabbitmq":              {"vmware:rabbitmq", "broadcom:rabbitmq"},
	"zabbix":                {"zabbix:zabbix"},
	"jenkins":               {"jenkins:jenkins"},
	"prometheus":            {"prometheus:prometheus"},
	"hashicorp-vault":       {"hashicorp:vault"},
	"opnsense":              {"opnsense:opnsense"},
	"garage":                {"deuxfleurs:garage"},
	"consul":                {"hashicorp:consul"},
	"grafana":               {"grafana:grafana"},
	"opensearch":            {"opensearch:opensearch"},
	"php":                   {"php:php"},
	"eclipse-temurin":       {"eclipse:temurin", "oracle:openjdk"},
	"oracle-database":       {"oracle:database_server"},
	// SQL Server has one NVD product per release; see sqlServerCPEProduct.
}

var cpeVersionRegex = regexp.MustCompile(`^v?(\d+(?:\.\d+)*)`)

// normalizeVersionForCPE extracts the leading numeric upstream version from
// distro/build-suffixed strings (e.g., "2.6.12-1+deb12u3" -> "2.6.12").
func normalizeVersionForCPE(version string) string {
	m := cpeVersionRegex.FindStringSubmatch(strings.TrimSpace(version))
	if len(m) < 2 {
		return ""
	}
	return m[1]
}

// CVEItem represents a single CVE entry returned for an installed version.
type CVEItem struct {
	ID       string
	Score    float64
	Severity string
	// URL is the advisory page; NVD's when empty.
	URL string
	// FixedVersion is the version fixing it: the package version for distro
	// advisories, the build for Windows and SQL Server.
	FixedVersion string
	// Summary is NVD's English description.
	Summary string
}

func (c CVEItem) link() string {
	if c.URL != "" {
		return c.URL
	}
	return "https://nvd.nist.gov/vuln/detail/" + c.ID
}

// CVEResult holds deduplicated, sorted CVEs and the total reported count.
type CVEResult struct {
	Items []CVEItem
	Total int
	// Incomplete is set when the lookup was skipped or a query failed, so an
	// empty result must not be read as "no known CVEs".
	Incomplete bool
}

type nvdResponse struct {
	TotalResults    int                `json:"totalResults"`
	Vulnerabilities []nvdVulnerability `json:"vulnerabilities"`
}

type nvdVulnerability struct {
	CVE nvdCVE `json:"cve"`
}

type nvdCVE struct {
	ID             string             `json:"id"`
	VulnStatus     string             `json:"vulnStatus"`
	Metrics        nvdMetrics         `json:"metrics"`
	Descriptions   []nvdDescription   `json:"descriptions"`
	Configurations []nvdConfiguration `json:"configurations"`
}

type nvdDescription struct {
	Lang  string `json:"lang"`
	Value string `json:"value"`
}

type nvdConfiguration struct {
	Operator string `json:"operator"`
	Nodes    []struct {
		CPEMatch []nvdCPEMatch `json:"cpeMatch"`
	} `json:"nodes"`
}

type nvdCPEMatch struct {
	Vulnerable            bool   `json:"vulnerable"`
	Criteria              string `json:"criteria"`
	VersionStartIncluding string `json:"versionStartIncluding"`
	VersionStartExcluding string `json:"versionStartExcluding"`
	VersionEndExcluding   string `json:"versionEndExcluding"`
	VersionEndIncluding   string `json:"versionEndIncluding"`
}

type nvdMetrics struct {
	CVSSMetricV40 []nvdCVSSMetric `json:"cvssMetricV40"`
	CVSSMetricV31 []nvdCVSSMetric `json:"cvssMetricV31"`
	CVSSMetricV30 []nvdCVSSMetric `json:"cvssMetricV30"`
	CVSSMetricV2  []nvdCVSSMetric `json:"cvssMetricV2"`
}

type nvdCVSSMetric struct {
	Type         string      `json:"type"`
	BaseSeverity string      `json:"baseSeverity"`
	CVSSData     nvdCVSSData `json:"cvssData"`
}

type nvdCVSSData struct {
	BaseScore    float64 `json:"baseScore"`
	BaseSeverity string  `json:"baseSeverity"`
}

// fetchCVEsForProduct queries NVD API v2 for CVEs affecting the given product
// and version. It is best-effort: on errors it returns what it got, marked
// Incomplete.
func fetchCVEsForProduct(client *http.Client, productSlug, version string) CVEResult {
	if VersionCheckConfig.CVE.Disabled {
		return CVEResult{Incomplete: true}
	}

	cpeVersion := normalizeVersionForCPE(version)
	if cpeVersion == "" {
		return CVEResult{Incomplete: true}
	}

	if productSlug == "mssqlserver" {
		product, ok := sqlServerCPEProduct(cpeVersion)
		if !ok {
			return CVEResult{Incomplete: true}
		}
		return fetchNVDAll(client, "a", "microsoft:"+product, cpeVersion)
	}

	cpes, ok := cveProductCPEMap[productSlug]
	if !ok || len(cpes) == 0 {
		return CVEResult{Incomplete: true}
	}
	incomplete := false

	nvdClient := ensureNVDClient(client)
	apiKey := nvdAPIKey()

	deduped := make(map[string]CVEItem)
	maxTotal := 0

	for _, vendorProduct := range cpes {
		cpeName := fmt.Sprintf("cpe:2.3:a:%s:%s:*:*:*:*:*:*:*", vendorProduct, cpeVersion)
		reqURL := fmt.Sprintf("%s?cpeName=%s&isVulnerable&resultsPerPage=%d", nvdAPIBase, url.QueryEscape(cpeName), nvdPageSize)

		parsed, err := nvdGet(nvdClient, reqURL, apiKey)
		if err != nil {
			log.Warn().Err(err).Str("product", productSlug).Str("cpe", cpeName).Msg("NVD API query failed")
			incomplete = true
			continue
		}

		skipped := 0
		for _, v := range parsed.Vulnerabilities {
			if hostOS != "windows" && windowsOnly(v.CVE.Configurations, vendorProduct) {
				skipped++
				continue
			}
			item, ok := cveItemFrom(v.CVE)
			if !ok {
				continue
			}
			if existing, exists := deduped[item.ID]; !exists || item.Score > existing.Score {
				deduped[item.ID] = item
			}
		}
		maxTotal = max(maxTotal, parsed.TotalResults-skipped)
	}

	if len(deduped) == 0 {
		return CVEResult{Incomplete: incomplete}
	}

	items := sortedCVEItems(deduped)
	total := len(items)
	if maxTotal > total {
		total = maxTotal
	}

	return CVEResult{
		Items:      items,
		Total:      total,
		Incomplete: incomplete,
	}
}

// hostOS is a variable so tests can stand in for other platforms.
var hostOS = runtime.GOOS

// windowsOnly reports whether NVD lists vendorProduct as vulnerable only in
// combination with Windows: every configuration naming it also requires a
// platform, and that is always Windows. The API's cpeName filter matches the
// product alone and ignores this condition.
func windowsOnly(configs []nvdConfiguration, vendorProduct string) bool {
	found := false
	for _, cfg := range configs {
		names, onWindows := false, false
		for _, node := range cfg.Nodes {
			windows := len(node.CPEMatch) > 0
			for _, m := range node.CPEMatch {
				if m.Vulnerable && cpeVendorProduct(m.Criteria) == vendorProduct {
					names = true
				}
				if m.Vulnerable || !strings.HasPrefix(m.Criteria, "cpe:2.3:o:microsoft:windows") {
					windows = false
				}
			}
			onWindows = onWindows || windows
		}
		if !names {
			continue
		}
		if cfg.Operator != "AND" || !onWindows {
			return false
		}
		found = true
	}
	return found
}

// fetchNVDAll returns every CVE NVD lists for one CPE name, across result
// pages, each with the version that fixes it for the given version when NVD
// records one. part is the CPE part: "a" for applications, "o" for operating
// systems. The result is Incomplete when a page failed or more pages remain.
func fetchNVDAll(client *http.Client, part, vendorProduct, version string) CVEResult {
	if VersionCheckConfig.CVE.Disabled {
		return CVEResult{Incomplete: true}
	}
	cpeName := fmt.Sprintf("cpe:2.3:%s:%s:%s:*:*:*:*:*:*:*", part, vendorProduct, version)
	nvdClient := ensureNVDClient(client)
	apiKey := nvdAPIKey()

	deduped := make(map[string]CVEItem)
	total, start, incomplete := 0, 0, false
	for page := 0; ; page++ {
		if page == nvdMaxPages {
			incomplete = true
			break
		}
		reqURL := fmt.Sprintf("%s?cpeName=%s&isVulnerable&resultsPerPage=%d&startIndex=%d", nvdAPIBase, url.QueryEscape(cpeName), nvdPageSize, start)
		parsed, err := nvdGet(nvdClient, reqURL, apiKey)
		if err != nil {
			log.Warn().Err(err).Str("cpe", cpeName).Int("start", start).Msg("NVD API query failed")
			incomplete = true
			break
		}
		total = parsed.TotalResults
		added := 0
		for _, v := range parsed.Vulnerabilities {
			item, ok := cveItemFrom(v.CVE)
			if !ok {
				continue
			}
			item.FixedVersion = nvdFixedVersion(v.CVE.Configurations, vendorProduct, version)
			if _, exists := deduped[item.ID]; !exists {
				added++
			}
			deduped[item.ID] = item
		}
		start += len(parsed.Vulnerabilities)
		// A page with nothing new means NVD ignored startIndex; stop rather
		// than ask for the same page again.
		if start >= total || len(parsed.Vulnerabilities) == 0 || added == 0 {
			break
		}
	}

	if start < total {
		incomplete = true
	}
	items := sortedCVEItems(deduped)
	return CVEResult{Items: items, Total: max(total, len(items)), Incomplete: incomplete}
}

// nvdFixedVersion returns the lowest version ending a vulnerable range of
// vendorProduct that contains version, or "" when NVD lists no such range,
// e.g. when it names the affected versions one by one.
func nvdFixedVersion(configs []nvdConfiguration, vendorProduct, version string) string {
	fixed := ""
	for _, cfg := range configs {
		for _, node := range cfg.Nodes {
			for _, m := range node.CPEMatch {
				if !m.Vulnerable || m.VersionEndExcluding == "" || cpeVendorProduct(m.Criteria) != vendorProduct {
					continue
				}
				if m.VersionStartIncluding != "" && compareVersions(version, m.VersionStartIncluding) < 0 {
					continue
				}
				if m.VersionStartExcluding != "" && compareVersions(version, m.VersionStartExcluding) <= 0 {
					continue
				}
				if compareVersions(version, m.VersionEndExcluding) >= 0 {
					continue
				}
				if fixed == "" || compareVersions(m.VersionEndExcluding, fixed) < 0 {
					fixed = m.VersionEndExcluding
				}
			}
		}
	}
	return fixed
}

// cpeVendorProduct returns the vendor:product of a CPE 2.3 name.
func cpeVendorProduct(cpe string) string {
	f := strings.Split(cpe, ":")
	if len(f) < 5 {
		return ""
	}
	return f[3] + ":" + f[4]
}

func nvdAPIKey() string {
	if key := strings.TrimSpace(VersionCheckConfig.CVE.APIKey); key != "" {
		return key
	}
	return strings.TrimSpace(os.Getenv("NVD_API_KEY"))
}

// nvdGet runs one NVD API request, paced by nvdWait.
func nvdGet(client *http.Client, reqURL, apiKey string) (nvdResponse, error) {
	var parsed nvdResponse
	req, err := http.NewRequest("GET", reqURL, nil)
	if err != nil {
		return parsed, err
	}
	req.Header.Set("Accept", "application/json")
	req.Header.Set("User-Agent", "Monokit/1.0")
	if apiKey != "" {
		req.Header.Set("apiKey", apiKey)
	}

	nvdWait(apiKey != "")
	resp, err := client.Do(req)
	if err != nil {
		return parsed, err
	}
	body, readErr := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return parsed, fmt.Errorf("NVD API returned %s", resp.Status)
	}
	if readErr != nil {
		return parsed, fmt.Errorf("reading NVD API response: %w", readErr)
	}
	if err := json.Unmarshal(body, &parsed); err != nil {
		return parsed, fmt.Errorf("parsing NVD API response: %w", err)
	}
	return parsed, nil
}

// cveItemFrom turns an NVD record into a CVEItem; rejected and deferred
// records are dropped.
func cveItemFrom(c nvdCVE) (CVEItem, bool) {
	if c.ID == "" || strings.EqualFold(c.VulnStatus, "Rejected") || strings.EqualFold(c.VulnStatus, "Deferred") {
		return CVEItem{}, false
	}
	score, severity := extractCVSS(c.Metrics)
	item := CVEItem{ID: c.ID, Score: score, Severity: severity}
	for _, d := range c.Descriptions {
		if d.Lang == "en" {
			item.Summary = d.Value
			break
		}
	}
	return item, true
}

// sortedCVEItems orders CVEs by score, highest first.
func sortedCVEItems(byID map[string]CVEItem) []CVEItem {
	items := make([]CVEItem, 0, len(byID))
	for _, item := range byID {
		items = append(items, item)
	}
	sort.Slice(items, func(i, j int) bool {
		if items[i].Score != items[j].Score {
			return items[i].Score > items[j].Score
		}
		return items[i].ID > items[j].ID
	})
	return items
}

func ensureNVDClient(client *http.Client) *http.Client {
	if client == nil {
		return &http.Client{Timeout: nvdRequestTimeout}
	}
	if client.Timeout > 0 && client.Timeout < nvdRequestTimeout {
		cloned := *client
		cloned.Timeout = nvdRequestTimeout
		return &cloned
	}
	return client
}

func extractCVSS(metrics nvdMetrics) (float64, string) {
	// Prefer CVSS v3.1 (Primary first), then v4.0, v3.0, and v2.
	for _, list := range [][]nvdCVSSMetric{
		metrics.CVSSMetricV31,
		metrics.CVSSMetricV40,
		metrics.CVSSMetricV30,
		metrics.CVSSMetricV2,
	} {
		if len(list) == 0 {
			continue
		}
		chosen := list[0]
		for _, m := range list {
			if strings.EqualFold(m.Type, "Primary") {
				chosen = m
				break
			}
		}
		severity := strings.ToUpper(strings.TrimSpace(chosen.CVSSData.BaseSeverity))
		if severity == "" {
			severity = strings.ToUpper(strings.TrimSpace(chosen.BaseSeverity))
		}
		if severity == "" {
			severity = severityFromScore(chosen.CVSSData.BaseScore)
		}
		return chosen.CVSSData.BaseScore, severity
	}

	return 0, "UNKNOWN"
}

func severityFromScore(score float64) string {
	switch {
	case score >= 9.0:
		return "CRITICAL"
	case score >= 7.0:
		return "HIGH"
	case score >= 4.0:
		return "MEDIUM"
	case score > 0:
		return "LOW"
	default:
		return "UNKNOWN"
	}
}

// formatCVEAlarmSection formats CVE findings for inclusion in an upgrade alarm.
func formatCVEAlarmSection(res CVEResult, maxItems int) string {
	if len(res.Items) == 0 {
		return ""
	}
	if maxItems <= 0 {
		maxItems = defaultMaxCVEItems
	}

	total := res.Total
	if total < len(res.Items) {
		total = len(res.Items)
	}

	counts := make(map[string]int)
	for _, item := range res.Items {
		if item.Severity != "" {
			counts[item.Severity]++
		}
	}

	var breakdown []string
	for _, sev := range []string{"CRITICAL", "HIGH", "MEDIUM", "LOW"} {
		if n := counts[sev]; n > 0 {
			breakdown = append(breakdown, fmt.Sprintf("%d %s", n, sev))
		}
	}

	var sb strings.Builder
	if len(breakdown) > 0 {
		fmt.Fprintf(&sb, "CVEs (%d total: %s):", total, strings.Join(breakdown, ", "))
	} else {
		fmt.Fprintf(&sb, "CVEs (%d total):", total)
	}

	limit := len(res.Items)
	if limit > maxItems {
		limit = maxItems
	}
	for i := 0; i < limit; i++ {
		item := res.Items[i]
		fmt.Fprintf(&sb, "\n- %s (%.1f %s) %s", item.ID, item.Score, item.Severity, item.link())
	}

	if total > limit {
		fmt.Fprintf(&sb, "\n(+%d more)", total-limit)
	}

	return sb.String()
}

func formatCVERedmineSubject(identifier, appName, currentVersion, latestVersion string, totalCVEs int) string {
	return fmt.Sprintf("%s için %s güvenlik güncellemesi gerekli (%s -> %s, %d CVE)", identifier, appName, currentVersion, latestVersion, totalCVEs)
}

func formatCVERedmineDescription(identifier, appName, currentVersion, latestVersion string, res CVEResult) string {
	if len(res.Items) == 0 {
		return ""
	}

	total := res.Total
	if total < len(res.Items) {
		total = len(res.Items)
	}

	counts := make(map[string]int)
	for _, item := range res.Items {
		if item.Severity != "" {
			counts[item.Severity]++
		}
	}

	var breakdown []string
	for _, sev := range []string{"CRITICAL", "HIGH", "MEDIUM", "LOW"} {
		if n := counts[sev]; n > 0 {
			breakdown = append(breakdown, fmt.Sprintf("%d %s", n, sev))
		}
	}

	var sb strings.Builder
	fmt.Fprintf(&sb, "**Sunucu:** %s\n", identifier)
	fmt.Fprintf(&sb, "**Uygulama:** %s\n", appName)
	fmt.Fprintf(&sb, "**Mevcut Sürüm:** %s\n", currentVersion)
	fmt.Fprintf(&sb, "**Güncel Sürüm:** %s\n", latestVersion)
	if len(breakdown) > 0 {
		fmt.Fprintf(&sb, "**Özet:** %d CVE (%s)\n\n", total, strings.Join(breakdown, ", "))
	} else {
		fmt.Fprintf(&sb, "**Özet:** %d CVE\n\n", total)
	}

	listed := res.Items
	if len(listed) > maxRedmineCVERows {
		listed = listed[:maxRedmineCVERows]
	}
	writeCVETable(&sb, listed)

	if total > len(listed) {
		fmt.Fprintf(&sb, "\n_(Toplam %d CVE'den en yüksek puanlı %d tanesi listelendi.)_", total, len(listed))
	}

	return sb.String()
}

// writeCVETable writes a Redmine (Markdown) table of CVEs, with a column for
// the fixing package version when the items carry one.
func writeCVETable(sb *strings.Builder, items []CVEItem) {
	withFix := false
	for _, item := range items {
		if item.FixedVersion != "" {
			withFix = true
			break
		}
	}
	if withFix {
		sb.WriteString("| CVE | CVSS | Seviye | Düzeltildiği Sürüm |\n")
		sb.WriteString("| --- | --- | --- | --- |\n")
	} else {
		sb.WriteString("| CVE | CVSS | Seviye |\n")
		sb.WriteString("| --- | --- | --- |\n")
	}
	for _, item := range items {
		fmt.Fprintf(sb, "| [%s](%s) | %.1f | %s |", item.ID, item.link(), item.Score, item.Severity)
		if withFix {
			fmt.Fprintf(sb, " %s |", item.FixedVersion)
		}
		sb.WriteString("\n")
	}
}

// formatDistroCVERedmineDescription describes a distro package with security
// updates waiting, listing CVEs without a fix yet separately.
func formatDistroCVERedmineDescription(identifier, appName string, pkg *installedPackage, target string, fixable, unfixed []CVEItem) string {
	var sb strings.Builder
	sb.WriteString(formatCVERedmineDescription(identifier, appName, pkg.Version, target, CVEResult{Items: fixable, Total: len(fixable)}))
	fmt.Fprintf(&sb, "\n\n**Paket:** `%s` (`%s`, %s güvenlik kayıtları)\n", pkg.Name, pkg.Source, pkg.Ecosystem)
	if len(unfixed) > 0 {
		fmt.Fprintf(&sb, "\n%s'de henüz düzeltmesi yayınlanmamış:\n\n", pkg.Ecosystem)
		writeCVETable(&sb, unfixed)
	}
	return sb.String()
}
