package common

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"regexp"
	"strings"
	"time"

	monocommon "github.com/monobilisim/monokit/common"
	"github.com/monobilisim/monokit/common/healthdb"
	issues "github.com/monobilisim/monokit/common/redmine/issues"
	"github.com/rs/zerolog/log"
)

var eolProductMap = map[string]string{
	"Proxmox VE":            "proxmox-ve",
	"PostgreSQL":            "postgresql",
	"MySQL":                 "mysql",
	"MariaDB":               "mariadb",
	"MongoDB":               "mongodb",
	"Redis":                 "redis",
	"Caddy":                 "caddy",
	"Nginx":                 "nginx",
	"HAProxy":               "haproxy",
	"Docker Engine":         "docker-engine",
	"Docker Client":         "docker-engine",
	"Proxmox Mail Gateway":  "proxmox-mail-gateway",
	"Proxmox Backup Server": "proxmox-backup-server",
	"RabbitMQ":              "rabbitmq",
	"Zabbix":                "zabbix",
	"Jenkins":               "jenkins",
	"Prometheus":            "prometheus",
	"Vault":                 "hashicorp-vault",
	"OPNsense":              "opnsense",
	"Garage":                "garage",
	"Consul":                "consul",
	"Grafana":               "grafana",
	"OpenSearch":            "opensearch",
	"PHP":                   "php",
	"Java":                  "eclipse-temurin",
}

// eolLookup resolves an AppVersion display name to its endoflife.date product
// slug and healthdb state key.
func eolLookup(appName string) (productSlug, stateKey string, ok bool) {
	if slug, exists := eolProductMap[appName]; exists {
		return slug, slug + "_eol", true
	}
	if strings.HasPrefix(appName, "Java (") && strings.HasSuffix(appName, ")") {
		p := strings.TrimSuffix(strings.TrimPrefix(appName, "Java ("), ")")
		return "eclipse-temurin", javaStoreKey(p) + "_eol", true
	}
	if inst, ok := strings.CutPrefix(appName, sqlServerAppPrefix); ok && strings.HasSuffix(inst, ")") {
		return "mssqlserver", sqlServerStoreKey(strings.TrimSuffix(inst, ")")) + "_eol", true
	}
	if home, ok := strings.CutPrefix(appName, oracleAppPrefix); ok && strings.HasSuffix(home, ")") {
		return "oracle-database", oracleStoreKey(strings.TrimSuffix(home, ")")) + "_eol", true
	}
	return "", "", false
}

// eolAlarmProducts are the products whose end of support raises an alarm by
// itself, without a newer release in the cycle: Oracle 12.1.0.2 is the last
// 12.1 release, so only its end of support says it must go.
var eolAlarmProducts = map[string]bool{
	"mssqlserver":     true,
	"oracle-database": true,
}

// normalizeVersionForEOL normalizes vendor-specific version formatting so
// cycle matching and comparisons against endoflife.date are accurate.
func normalizeVersionForEOL(productSlug, version string) string {
	switch productSlug {
	case "mssqlserver":
		// endoflife.date appends the update name: "16.0.4335.5 CU28+GDR".
		if f := strings.Fields(version); len(f) > 0 {
			return f[0]
		}
		return version
	case "oracle-database":
		return normalizeOracleVersion(version)
	case "eclipse-temurin":
		if idx := strings.IndexByte(version, '+'); idx != -1 {
			version = version[:idx]
		}
		if strings.HasPrefix(version, "1.8.0_") {
			version = "8.0." + strings.TrimPrefix(version, "1.8.0_")
		}
	}
	return version
}

type EOLCycle struct {
	Cycle             string      `json:"cycle"`
	ReleaseLabel      string      `json:"releaseLabel"`
	Latest            string      `json:"latest"`
	LatestGdr         string      `json:"latestGdr"`
	LatestReleaseDate string      `json:"latestReleaseDate"`
	ReleaseDate       string      `json:"releaseDate"`
	LTS               interface{} `json:"lts"`
	// EOL is the end of security support: a date, or a boolean.
	EOL any `json:"eol"`
	// ExtendedSupport is the end of paid extended support: a date, or a
	// boolean.
	ExtendedSupport any `json:"extendedSupport"`
}

// eolDate reads an endoflife.date date-or-boolean field: ended reports
// whether the date has passed (or the boolean is true).
func eolDate(v any, now time.Time) (date string, ended bool) {
	switch x := v.(type) {
	case bool:
		return "", x
	case string:
		t, err := time.Parse("2006-01-02", x)
		if err != nil {
			return "", false
		}
		return x, now.After(t)
	}
	return "", false
}

// cycleLabel names a cycle the way its vendor does ("12c Release 1").
func cycleLabel(c *EOLCycle) string {
	label := strings.TrimSpace(strings.ReplaceAll(c.ReleaseLabel, "'__CODENAME__'", ""))
	if label == "" {
		return c.Cycle
	}
	return label
}

// cycleEOLNote describes a cycle whose security support has ended, or returns
// "" while it is supported.
func cycleEOLNote(c *EOLCycle, now time.Time) string {
	date, ended := eolDate(c.EOL, now)
	if !ended {
		return ""
	}
	note := cycleLabel(c) + " reached end of support"
	if date != "" {
		note += " on " + date
	}
	switch ext, extEnded := eolDate(c.ExtendedSupport, now); {
	case ext != "" && extEnded:
		note += " (extended support ended " + ext + ")"
	case ext != "":
		note += " (paid extended support until " + ext + ")"
	}
	return note
}

// newestSupportedLatest returns the latest release of the newest cycle still
// in security support; endoflife.date lists cycles newest first.
func newestSupportedLatest(cycles []EOLCycle, now time.Time) string {
	for i := range cycles {
		if _, ended := eolDate(cycles[i].EOL, now); !ended {
			return cycles[i].Latest
		}
	}
	return ""
}

// matchEOLCycle finds the cycle of the installed version.
func matchEOLCycle(productSlug string, cycles []EOLCycle, normalizedCurrent string) *EOLCycle {
	if productSlug == "mssqlserver" {
		return matchSQLServerCycle(cycles, normalizedCurrent)
	}
	for i, c := range cycles {
		if normalizedCurrent == c.Cycle || strings.HasPrefix(normalizedCurrent, c.Cycle+".") || strings.HasPrefix(normalizedCurrent, c.Cycle+"-") || strings.HasPrefix(normalizedCurrent, c.Cycle+"_") {
			return &cycles[i]
		}
	}
	return nil
}

// cycleLatest returns the release the installed version should move to
// within its cycle.
func cycleLatest(productSlug string, c *EOLCycle, normalizedCurrent string) string {
	if productSlug == "mssqlserver" {
		return sqlServerTargetBuild(c, normalizedCurrent)
	}
	return c.Latest
}

var versionTokenRegex = regexp.MustCompile(`[0-9]+|[A-Za-z]+`)

// compareVersions compares two version strings token by token. Separators
// (., -, _, +) are interchangeable, so a FreeBSD style package revision such
// as OPNsense's 26.7.4_1 sorts above the plain 26.7.4 it patches. Alphabetic
// tokens (rc, beta, ...) mark pre-releases and sort below the release they
// lead up to.
func compareVersions(v1, v2 string) int {
	t1 := versionTokenRegex.FindAllString(v1, -1)
	t2 := versionTokenRegex.FindAllString(v2, -1)

	maxLen := len(t1)
	if len(t2) > maxLen {
		maxLen = len(t2)
	}

	for i := 0; i < maxLen; i++ {
		var s1, s2 string
		if i < len(t1) {
			s1 = t1[i]
		}
		if i < len(t2) {
			s2 = t2[i]
		}

		r1, r2 := versionTokenRank(s1), versionTokenRank(s2)
		if r1 != r2 {
			if r1 > r2 {
				return 1
			}
			return -1
		}

		var cmp int
		switch r1 {
		case versionTokenNumeric:
			cmp = compareNumericToken(s1, s2)
		case versionTokenAlpha:
			cmp = strings.Compare(strings.ToLower(s1), strings.ToLower(s2))
		}
		if cmp != 0 {
			return cmp
		}
	}
	return 0
}

const (
	versionTokenAlpha = iota
	versionTokenAbsent
	versionTokenNumeric
)

// versionTokenRank orders the token kinds: a pre-release marker sorts below a
// missing token, which in turn sorts below an extra numeric token.
func versionTokenRank(s string) int {
	switch {
	case s == "":
		return versionTokenAbsent
	case s[0] >= '0' && s[0] <= '9':
		return versionTokenNumeric
	default:
		return versionTokenAlpha
	}
}

// compareNumericToken compares two digit-only tokens without the overflow
// risk of parsing them into ints.
func compareNumericToken(s1, s2 string) int {
	s1 = strings.TrimLeft(s1, "0")
	s2 = strings.TrimLeft(s2, "0")
	if len(s1) != len(s2) {
		if len(s1) > len(s2) {
			return 1
		}
		return -1
	}
	return strings.Compare(s1, s2)
}

// eolAPIBase is the endoflife.date API root; tests point it at a local server.
var eolAPIBase = "https://endoflife.date/api"

// eolLockTimeout bounds how long a run waits for another monokit process that
// is checking the same product.
const eolLockTimeout = 30 * time.Second

func CheckLatestVersions(apps []AppVersion) {
	loadVersionCheckConfig()
	client := &http.Client{Timeout: 10 * time.Second}

	for _, app := range apps {
		if rel, ok := windowsServerReleaseByName(app.Name); ok {
			checkWindowsServer(client, app, rel)
			continue
		}
		if rel, ok := windowsClientReleaseByName(app.Name); ok {
			checkWindowsClient(client, app, rel)
			continue
		}
		checkLatestVersion(client, app)
	}
}

// fetchEOLCycles returns a product's cycles from endoflife.date.
func fetchEOLCycles(client *http.Client, productSlug string) ([]EOLCycle, error) {
	req, err := http.NewRequest("GET", fmt.Sprintf("%s/%s.json", eolAPIBase, productSlug), nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Accept", "application/json")
	req.Header.Set("User-Agent", "Monokit/1.0")

	resp, err := client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("endoflife.date returned %s", resp.Status)
	}
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		return nil, err
	}
	var cycles []EOLCycle
	if err := json.Unmarshal(body, &cycles); err != nil {
		return nil, err
	}
	return cycles, nil
}

// fetchEOLCycle returns one named cycle of a product.
func fetchEOLCycle(client *http.Client, productSlug, cycle string) (*EOLCycle, bool) {
	cycles, err := fetchEOLCycles(client, productSlug)
	if err != nil {
		log.Debug().Err(err).Str("product", productSlug).Msg("Failed to fetch from endoflife.date")
		return nil, false
	}
	for i := range cycles {
		if cycles[i].Cycle == cycle {
			return &cycles[i], true
		}
	}
	return nil, false
}

// checkLatestVersion alarms once for each newer release in the cycle of the
// installed version. Reading the state, alarming and saving the state run
// under a lock shared by every monokit process: overlapping runs (e.g. cron
// runs piled up behind a stalled host) otherwise all read the same state and
// all send the alarm.
func checkLatestVersion(client *http.Client, app AppVersion) {
	productSlug, key, ok := eolLookup(app.Name)
	if !ok {
		return
	}

	currentVersion := app.NewVersion
	if currentVersion == "" {
		currentVersion = app.OldVersion
	}
	if currentVersion == "" {
		return
	}

	normalizedCurrent := normalizeVersionForEOL(productSlug, currentVersion)

	pkg := lookupPackage(app.Name, productSlug, currentVersion)
	if pkg != nil {
		log.Debug().Str("app", app.Name).Str("package", pkg.Name).Str("version", pkg.Version).Str("ecosystem", pkg.Ecosystem).
			Int("changelog_cves", len(pkg.FixedCVEs)).Msg("Detected installed package")
	}
	if pkg != nil && pkg.Ecosystem != "" && !VersionCheckConfig.CVE.Disabled {
		// The distribution maintains it: its advisories, not the upstream
		// release, say whether it needs an update.
		checkDistroPackage(client, app, productSlug, key, pkg)
		return
	}

	unlock, err := healthdb.Lock("eol_alarm", key, eolLockTimeout)
	if err != nil {
		if errors.Is(err, healthdb.ErrLockTimeout) {
			log.Warn().Str("app", app.Name).Dur("timeout", eolLockTimeout).Msg("Another monokit process is still checking this app's latest version; skipping this run")
			return
		}
		// The lock itself is broken (e.g. lock dir not writable). Carry on
		// unlocked rather than stop checking altogether.
		log.Error().Err(err).Str("app", app.Name).Msg("Failed to take EOL alarm lock; continuing without it")
		unlock = func() {}
	}
	defer unlock()

	jsonStr, _, _, found, err := healthdb.GetJSON("eol_alarm", key)
	if err != nil {
		// An unreadable state is not an empty one: treating it as "never
		// notified" re-sends an alarm that already went out.
		log.Error().Err(err).Str("app", app.Name).Msg("Failed to read EOL alarm state; skipping this run")
		return
	}

	var state struct {
		NotifiedVersion string `json:"notified_version"`
		// NotifiedEOL is the cycle whose end of support was alarmed.
		NotifiedEOL   string    `json:"notified_eol,omitempty"`
		AppVersion    string    `json:"app_version"`
		LastCheckTime time.Time `json:"last_check_time"`
	}
	if found && jsonStr != "" {
		json.Unmarshal([]byte(jsonStr), &state)
	}

	if state.AppVersion == currentVersion {
		if state.NotifiedVersion != "" && compareVersions(normalizeVersionForEOL(productSlug, state.NotifiedVersion), normalizedCurrent) > 0 {
			return
		}
		if time.Since(state.LastCheckTime) < 24*time.Hour {
			return
		}
	}

	cycles, err := fetchEOLCycles(client, productSlug)
	if err != nil {
		log.Debug().Err(err).Str("app", app.Name).Msg("Failed to fetch from endoflife.date")
		return
	}

	matchedCycle := matchEOLCycle(productSlug, cycles, normalizedCurrent)
	if matchedCycle == nil {
		log.Debug().Str("app", app.Name).Str("version", currentVersion).Msg("Could not find matching cycle on endoflife.date")
	} else {
		issueService := "cve_" + key
		noCVEsLeft := fmt.Sprintf("%s için %s %s sürümünde bilinen açık CVE kalmadı, kapatılıyor.", monocommon.Config.Identifier, app.Name, currentVersion)
		latest := cycleLatest(productSlug, matchedCycle, normalizedCurrent)
		normalizedLatest := normalizeVersionForEOL(productSlug, latest)
		eolNote := ""
		if eolAlarmProducts[productSlug] {
			eolNote = cycleEOLNote(matchedCycle, time.Now())
		}
		alarm := updateAlarm{client: client, app: app, pkg: pkg, productSlug: productSlug, issueService: issueService,
			noCVEsLeft: noCVEsLeft, normalizedCurrent: normalizedCurrent, currentVersion: currentVersion}

		switch {
		case compareVersions(normalizedLatest, normalizedCurrent) > 0:
			if state.NotifiedVersion != latest {
				headline := fmt.Sprintf("Update required: %s version %s is out (you have %s)", app.Name, latest, currentVersion)
				if eolNote != "" {
					headline += "\nEnd of life: " + eolNote
					state.NotifiedEOL = matchedCycle.Cycle
				}
				alarm.send(headline, latest)
				state.NotifiedVersion = latest
			} else if state.AppVersion != currentVersion && !VersionCheckConfig.CVE.Disabled {
				// Updated within the cycle: CVEs it fixes may close the issue.
				cveRes := fetchAppCVEs(client, pkg, productSlug, normalizedCurrent)
				if cveRes.Incomplete {
					// Keep the old version in the state so the next run retries.
					return
				}
				if len(cveRes.Items) == 0 {
					issues.CheckUp(issueService, noCVEsLeft)
				}
			}
		case eolNote != "":
			// The newest release of a cycle out of support: moving to a
			// supported release is the only update left.
			if state.NotifiedEOL != matchedCycle.Cycle {
				target := newestSupportedLatest(cycles, time.Now())
				headline := fmt.Sprintf("End of life: %s %s: %s", app.Name, currentVersion, eolNote)
				if target != "" {
					headline += fmt.Sprintf("; the newest supported release is %s", target)
				}
				alarm.send(headline, target)
				state.NotifiedEOL = matchedCycle.Cycle
			}
		default:
			issues.CheckUp(issueService, fmt.Sprintf("%s için %s sürümü %s olarak güncellendi, kapatılıyor.", monocommon.Config.Identifier, app.Name, currentVersion))
		}
	}

	state.AppVersion = currentVersion
	state.LastCheckTime = time.Now()
	b, _ := json.Marshal(state)
	if err := healthdb.PutJSON("eol_alarm", key, string(b), nil, time.Now()); err != nil {
		log.Error().Err(err).Str("app", app.Name).Msg("Failed to save EOL alarm state")
	}
}

// updateAlarm sends an app's update alarm with its CVEs, and opens or closes
// the app's Redmine CVE issue to match.
type updateAlarm struct {
	client            *http.Client
	app               AppVersion
	pkg               *installedPackage
	productSlug       string
	issueService      string
	noCVEsLeft        string
	normalizedCurrent string
	currentVersion    string
}

func (a updateAlarm) send(headline, target string) {
	msg := fmt.Sprintf("[versionCheck - %s] [:warning:] %s", monocommon.Config.Identifier, headline)
	cveRes := fetchAppCVEs(a.client, a.pkg, a.productSlug, a.normalizedCurrent)
	if len(cveRes.Items) == 0 && !cveRes.Incomplete {
		issues.CheckUp(a.issueService, a.noCVEsLeft)
	}
	if cveSection := formatCVEAlarmSection(cveRes, VersionCheckConfig.CVE.MaxItems); cveSection != "" {
		msg += "\n" + cveSection
	}
	if len(cveRes.Items) > 0 {
		subject := formatCVERedmineSubject(monocommon.Config.Identifier, a.app.Name, a.currentVersion, target, cveRes.Total)
		description := formatCVERedmineDescription(monocommon.Config.Identifier, a.app.Name, a.currentVersion, target, cveRes)
		issues.CheckDown(a.issueService, subject, description, true, 0)
		if id := issues.Show(a.issueService); id != "" {
			msg += "\n\nRedmine Issue: " + monocommon.GetRedmineDisplayUrl() + "/issues/" + id
		}
	}
	log.Info().Str("app", a.app.Name).Str("target", target).Str("current", a.currentVersion).Int("cves", cveRes.Total).Msg("Sending update alarm")

	monocommon.Alarm(msg, "", "", false)
}
