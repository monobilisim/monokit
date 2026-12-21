//go:build linux

package common

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	monocommon "github.com/monobilisim/monokit/common"
	"github.com/monobilisim/monokit/common/healthdb"
)

// A package from a third-party repository keeps the upstream version, so NVD
// applies, but CVEs its changelog records as fixed must stay out of the alarm
// and the Redmine issue, and the issue must close once a package update fixes
// the rest, but not while NVD is unreachable.
func TestCheckLatestVersions_PackageBackportedCVEs(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("as root healthdb uses the system database")
	}

	const key = "haproxy_eol"
	statKey := "cve_" + key + ":redmine:stat"
	cleanup := func() {
		_ = healthdb.Delete("eol_alarm", key)
		_ = healthdb.Delete("redmine", statKey)
		_ = healthdb.Delete("redmine", "cve_"+key+":redmine:issue")
	}
	cleanup()
	defer cleanup()

	eol := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Write([]byte(`[{"cycle":"3.0","latest":"3.0.33"}]`))
	}))
	defer eol.Close()

	var nvdDown atomic.Bool
	nvd := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if nvdDown.Load() {
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		w.Write([]byte(`{"totalResults": 3, "vulnerabilities": [
			{"cve": {"id": "CVE-2026-55203", "vulnStatus": "Analyzed", "metrics": {"cvssMetricV31": [{"type": "Primary", "cvssData": {"baseScore": 9.1, "baseSeverity": "CRITICAL"}}]}}},
			{"cve": {"id": "CVE-2025-11230", "vulnStatus": "Analyzed", "metrics": {"cvssMetricV31": [{"type": "Primary", "cvssData": {"baseScore": 7.5, "baseSeverity": "HIGH"}}]}}},
			{"cve": {"id": "CVE-2026-26081", "vulnStatus": "Analyzed", "metrics": {"cvssMetricV31": [{"type": "Primary", "cvssData": {"baseScore": 4.8, "baseSeverity": "MEDIUM"}}]}}}
		]}`))
	}))
	defer nvd.Close()

	var mu sync.Mutex
	var issueDescriptions, alarms []string
	redmine := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == "GET" && strings.HasPrefix(r.URL.Path, "/issues.json"):
			w.Write([]byte(`{"issues": []}`))
		case r.Method == "POST" && r.URL.Path == "/issues.json":
			var payload struct {
				Issue struct {
					Description string `json:"description"`
				} `json:"issue"`
			}
			_ = json.NewDecoder(r.Body).Decode(&payload)
			mu.Lock()
			issueDescriptions = append(issueDescriptions, payload.Issue.Description)
			mu.Unlock()
			w.WriteHeader(http.StatusCreated)
			w.Write([]byte(`{"issue": {"id": 99999}}`))
		default:
			w.Write([]byte(`{}`))
		}
	}))
	defer redmine.Close()

	webhook := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		mu.Lock()
		alarms = append(alarms, string(b))
		mu.Unlock()
		w.Write([]byte(`{"result":"success"}`))
	}))
	defer webhook.Close()

	oldEOL, oldNVD, oldLookup := eolAPIBase, nvdAPIBase, lookupPackage
	oldAlarm, oldRedmine := monocommon.Config.Alarm, monocommon.Config.Redmine
	oldIdent, oldCfg := monocommon.Config.Identifier, VersionCheckConfig.CVE
	defer func() {
		eolAPIBase, nvdAPIBase, lookupPackage = oldEOL, oldNVD, oldLookup
		monocommon.Config.Alarm, monocommon.Config.Redmine = oldAlarm, oldRedmine
		monocommon.Config.Identifier, VersionCheckConfig.CVE = oldIdent, oldCfg
	}()

	eolAPIBase = eol.URL
	nvdAPIBase = nvd.URL
	monocommon.Config.Identifier = "yedas-prod-pgsql2"
	monocommon.Config.Alarm.Enabled = true
	monocommon.Config.Alarm.Webhook_urls = []string{webhook.URL}
	monocommon.Config.Redmine.Enabled = true
	monocommon.Config.Redmine.Url = redmine.URL
	monocommon.Config.Redmine.Display_url = redmine.URL
	monocommon.Config.Redmine.Project_id = "yedas"
	monocommon.Config.Redmine.Api_key = "test-redmine-key"
	VersionCheckConfig.CVE.Disabled = false
	VersionCheckConfig.CVE.MaxItems = 5

	// A third-party build (no OSV ecosystem) whose changelog lists fixes.
	lookupPackage = func(appName, productSlug, version string) *installedPackage {
		fixed := map[string][]string{
			"3.0.11-1~bpo13+1": {"CVE-2025-11230", "CVE-2026-26081"},
			"3.0.11-1~bpo13+2": {"CVE-2025-11230", "CVE-2026-26081", "CVE-2026-55203"},
		}[version]
		pkg := &installedPackage{Name: "haproxy", Source: "haproxy", Version: version, FixedCVEs: map[string]bool{}}
		for _, id := range fixed {
			pkg.FixedCVEs[id] = true
		}
		return pkg
	}

	CheckLatestVersions([]AppVersion{{Name: "HAProxy", OldVersion: "3.0.11-1~bpo13+1"}})

	mu.Lock()
	if len(issueDescriptions) != 1 || len(alarms) != 1 {
		mu.Unlock()
		t.Fatalf("got %d issues and %d alarms, want 1 each", len(issueDescriptions), len(alarms))
	}
	for name, text := range map[string]string{"issue": issueDescriptions[0], "alarm": alarms[0]} {
		if !strings.Contains(text, "CVE-2026-55203") {
			t.Errorf("%s misses the CVE the package does not fix yet:\n%s", name, text)
		}
		for _, fixed := range []string{"CVE-2025-11230", "CVE-2026-26081"} {
			if strings.Contains(text, fixed) {
				t.Errorf("%s lists %s, which the package already fixes:\n%s", name, fixed, text)
			}
		}
	}
	mu.Unlock()

	// The security update lands while NVD is down: nothing is known, so the
	// issue stays open and the next run retries.
	nvdDown.Store(true)
	CheckLatestVersions([]AppVersion{{Name: "HAProxy", OldVersion: "3.0.11-1~bpo13+1", NewVersion: "3.0.11-1~bpo13+2"}})
	if _, _, _, found, _ := healthdb.GetJSON("redmine", statKey); !found {
		t.Fatal("issue closed although NVD could not be queried")
	}

	nvdDown.Store(false)
	CheckLatestVersions([]AppVersion{{Name: "HAProxy", OldVersion: "3.0.11-1~bpo13+2"}})
	if _, _, _, found, _ := healthdb.GetJSON("redmine", statKey); found {
		t.Fatal("issue still open although the package fixes every CVE")
	}
	if len(alarms) != 1 {
		t.Errorf("got %d alarms, want no new alarm for an update within the cycle", len(alarms))
	}
}

// A package may carry a more precise upstream version than its binary reports
// (Ubuntu's mysql-server 8.4.13.1 ships a mysqld saying 8.4.13); a different
// release must still not match.
func TestSameUpstream(t *testing.T) {
	for _, c := range []struct {
		pkg, detected string
		want          bool
	}{
		{"8.4.13.1-0ubuntu0.26.04.1", "8.4.13", true},
		{"8.4.13-0ubuntu0.26.04.2", "8.4.13", true},
		{"3.0.11-1+deb13u5", "3.0.11", true},
		{"1:10.11.6-0+deb12u1", "10.11.6", true},
		{"8.4.130-1", "8.4.13", false},
		{"8.4.14-1", "8.4.13", false},
		{"8.4-1", "8.4.13", false},
	} {
		if got := sameUpstream(c.pkg, c.detected); got != c.want {
			t.Errorf("sameUpstream(%q, %q) = %v, want %v", c.pkg, c.detected, got, c.want)
		}
	}
}
