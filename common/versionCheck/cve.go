package common

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"regexp"
	"sort"
	"strings"
	"time"

	"github.com/rs/zerolog/log"
)

// nvdAPIBase is the NVD CVE API v2 root; tests point it at a local server.
var nvdAPIBase = "https://services.nvd.nist.gov/rest/json/cves/2.0"

const (
	defaultMaxCVEItems = 5
	nvdRequestTimeout  = 15 * time.Second
)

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
	// FixedVersion is the package version fixing it, for distro advisories.
	FixedVersion string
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
	ID         string     `json:"id"`
	VulnStatus string     `json:"vulnStatus"`
	Metrics    nvdMetrics `json:"metrics"`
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

	cpes, ok := cveProductCPEMap[productSlug]
	if !ok || len(cpes) == 0 {
		return CVEResult{Incomplete: true}
	}

	cpeVersion := normalizeVersionForCPE(version)
	if cpeVersion == "" {
		return CVEResult{Incomplete: true}
	}
	incomplete := false

	nvdClient := ensureNVDClient(client)
	apiKey := strings.TrimSpace(VersionCheckConfig.CVE.APIKey)
	if apiKey == "" {
		apiKey = strings.TrimSpace(os.Getenv("NVD_API_KEY"))
	}

	deduped := make(map[string]CVEItem)
	maxTotal := 0

	for _, vendorProduct := range cpes {
		cpeName := fmt.Sprintf("cpe:2.3:a:%s:%s:*:*:*:*:*:*:*", vendorProduct, cpeVersion)
		reqURL := fmt.Sprintf("%s?cpeName=%s&isVulnerable&resultsPerPage=2000", nvdAPIBase, url.QueryEscape(cpeName))

		req, err := http.NewRequest("GET", reqURL, nil)
		if err != nil {
			log.Debug().Err(err).Str("product", productSlug).Str("cpe", cpeName).Msg("Failed to build NVD API request")
			incomplete = true
			continue
		}
		req.Header.Set("Accept", "application/json")
		req.Header.Set("User-Agent", "Monokit/1.0")
		if apiKey != "" {
			req.Header.Set("apiKey", apiKey)
		}

		resp, err := nvdClient.Do(req)
		if err != nil {
			log.Debug().Err(err).Str("product", productSlug).Str("cpe", cpeName).Msg("Failed to query NVD API")
			incomplete = true
			continue
		}

		body, readErr := io.ReadAll(resp.Body)
		resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			log.Warn().Int("status", resp.StatusCode).Str("product", productSlug).Str("cpe", cpeName).Msg("Non-200 response from NVD API")
			incomplete = true
			continue
		}
		if readErr != nil {
			log.Debug().Err(readErr).Str("product", productSlug).Msg("Failed to read NVD API response")
			incomplete = true
			continue
		}

		var parsed nvdResponse
		if err := json.Unmarshal(body, &parsed); err != nil {
			log.Debug().Err(err).Str("product", productSlug).Msg("Failed to parse NVD API response")
			incomplete = true
			continue
		}

		if parsed.TotalResults > maxTotal {
			maxTotal = parsed.TotalResults
		}

		for _, v := range parsed.Vulnerabilities {
			if v.CVE.ID == "" || strings.EqualFold(v.CVE.VulnStatus, "Rejected") || strings.EqualFold(v.CVE.VulnStatus, "Deferred") {
				continue
			}

			score, severity := extractCVSS(v.CVE.Metrics)
			item := CVEItem{
				ID:       v.CVE.ID,
				Score:    score,
				Severity: severity,
			}

			if existing, exists := deduped[item.ID]; !exists || item.Score > existing.Score {
				deduped[item.ID] = item
			}
		}
	}

	if len(deduped) == 0 {
		return CVEResult{Incomplete: incomplete}
	}

	items := make([]CVEItem, 0, len(deduped))
	for _, item := range deduped {
		items = append(items, item)
	}

	sort.Slice(items, func(i, j int) bool {
		if items[i].Score != items[j].Score {
			return items[i].Score > items[j].Score
		}
		return items[i].ID > items[j].ID
	})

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

	writeCVETable(&sb, res.Items)

	if res.Total > len(res.Items) {
		fmt.Fprintf(&sb, "\n_(Toplam %d CVE'den %d tanesi listelendi.)_", res.Total, len(res.Items))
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
