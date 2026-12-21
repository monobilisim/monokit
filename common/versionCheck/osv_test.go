//go:build linux

package common

import (
	"encoding/json"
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

// A Debian-built haproxy is judged on Debian's advisories: the alarm and the
// issue name the fixing package version, CVEs Debian has not fixed are listed
// without opening an issue of their own, the upstream release never comes
// into it, and the issue closes once the update is installed, but not while
// OSV is unreachable.
func TestCheckLatestVersions_DistroPackage(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("as root healthdb uses the system database")
	}

	const key = "haproxy_eol"
	statKey := "cve_" + key + ":redmine:stat"
	cleanup := func() {
		_ = healthdb.Delete("cve_alarm", key)
		_ = healthdb.Delete("redmine", statKey)
		_ = healthdb.Delete("redmine", "cve_"+key+":redmine:issue")
	}
	cleanup()
	defer cleanup()

	var eolCalls atomic.Int32
	eol := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		eolCalls.Add(1)
		w.Write([]byte(`[{"cycle":"3.0","latest":"3.0.33"}]`))
	}))
	defer eol.Close()

	unfixedOnly := `{"id": "DEBIAN-CVE-2026-155439", "severity": [{"type": "CVSS_V3", "score": "CVSS:3.1/AV:N/AC:L/PR:N/UI:N/S:U/C:N/I:N/A:H"}],
		"affected": [{"package": {"name": "haproxy", "ecosystem": "Debian:13"}, "ranges": [{"type": "ECOSYSTEM", "events": [{"introduced": "0"}]}]}]}`
	var osvDown atomic.Bool
	osv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if osvDown.Load() {
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		var q osvQuery
		_ = json.NewDecoder(r.Body).Decode(&q)
		if q.Package.Name != "haproxy" || q.Package.Ecosystem != "Debian:13" {
			t.Errorf("OSV queried for %+v", q.Package)
		}
		if q.Version == "3.0.11-1+deb13u5" {
			w.Write([]byte(`{"vulns": [` + unfixedOnly + `]}`))
			return
		}
		// One record per CVE plus a DSA bundling the same CVE.
		w.Write([]byte(`{"vulns": [
			{"id": "DEBIAN-CVE-2026-55203", "severity": [{"type": "CVSS_V3", "score": "CVSS:3.1/AV:N/AC:L/PR:N/UI:N/S:U/C:N/I:H/A:H"}],
			 "affected": [{"package": {"name": "haproxy", "ecosystem": "Debian:13"}, "ranges": [{"type": "ECOSYSTEM", "events": [{"introduced": "0"}, {"fixed": "3.0.11-1+deb13u5"}]}]},
			              {"package": {"name": "haproxy", "ecosystem": "Debian:14"}, "ranges": [{"type": "ECOSYSTEM", "events": [{"introduced": "0"}, {"fixed": "3.2.20-1"}]}]}]},
			{"id": "DSA-6638-1", "upstream": ["CVE-2026-55203", "DEBIAN-CVE-2026-55203"],
			 "affected": [{"package": {"name": "haproxy", "ecosystem": "Debian:13"}, "ranges": [{"type": "ECOSYSTEM", "events": [{"introduced": "0"}, {"fixed": "3.0.11-1+deb13u5"}]}]}]},
			` + unfixedOnly + `
		]}`))
	}))
	defer osv.Close()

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
		var body struct{ Text string }
		_ = json.NewDecoder(r.Body).Decode(&body)
		mu.Lock()
		alarms = append(alarms, body.Text)
		mu.Unlock()
		w.Write([]byte(`{"result":"success"}`))
	}))
	defer webhook.Close()

	nvd := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Write([]byte(`{"totalResults": 0, "vulnerabilities": []}`))
	}))
	defer nvd.Close()

	oldEOL, oldOSV, oldNVD, oldLookup := eolAPIBase, osvAPIBase, nvdAPIBase, lookupPackage
	oldAlarm, oldRedmine := monocommon.Config.Alarm, monocommon.Config.Redmine
	oldIdent, oldCfg := monocommon.Config.Identifier, VersionCheckConfig.CVE
	defer func() {
		eolAPIBase, osvAPIBase, nvdAPIBase, lookupPackage = oldEOL, oldOSV, oldNVD, oldLookup
		monocommon.Config.Alarm, monocommon.Config.Redmine = oldAlarm, oldRedmine
		monocommon.Config.Identifier, VersionCheckConfig.CVE = oldIdent, oldCfg
	}()

	eolAPIBase = eol.URL
	osvAPIBase = osv.URL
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

	lookupPackage = func(appName, productSlug, version string) *installedPackage {
		return &installedPackage{Name: "haproxy", Source: "haproxy", Version: version, Ecosystem: "Debian:13"}
	}

	CheckLatestVersions([]AppVersion{{Name: "HAProxy", OldVersion: "3.0.11-1+deb13u4"}})

	mu.Lock()
	if len(issueDescriptions) != 1 || len(alarms) != 1 {
		mu.Unlock()
		t.Fatalf("got %d issues and %d alarms, want 1 each", len(issueDescriptions), len(alarms))
	}
	desc, alarm := issueDescriptions[0], alarms[0]
	mu.Unlock()

	if !strings.Contains(alarm, "3.0.11-1+deb13u4 -> 3.0.11-1+deb13u5") || strings.Contains(alarm, "3.0.33") {
		t.Errorf("alarm should name the fixing package, not the upstream release:\n%s", alarm)
	}
	if !strings.Contains(alarm, "CVE-2026-55203 (9.1 CRITICAL) https://security-tracker.debian.org/tracker/CVE-2026-55203") {
		t.Errorf("alarm misses the scored Debian advisory:\n%s", alarm)
	}
	if strings.Count(desc, "CVE-2026-55203](") != 1 {
		t.Errorf("CVE reported by two advisories must be listed once:\n%s", desc)
	}
	if !strings.Contains(desc, "| 3.0.11-1+deb13u5 |") || !strings.Contains(desc, "CVE-2026-155439") {
		t.Errorf("issue misses the fixing version or the unfixed CVE:\n%s", desc)
	}
	if eolCalls.Load() != 0 {
		t.Errorf("upstream releases were queried %d times for a distro package", eolCalls.Load())
	}

	// The update is installed while OSV is down: the issue stays open.
	osvDown.Store(true)
	CheckLatestVersions([]AppVersion{{Name: "HAProxy", OldVersion: "3.0.11-1+deb13u4", NewVersion: "3.0.11-1+deb13u5"}})
	if _, _, _, found, _ := healthdb.GetJSON("redmine", statKey); !found {
		t.Fatal("issue closed although OSV could not be queried")
	}

	// Only a CVE without a published fix remains: nothing to install.
	osvDown.Store(false)
	CheckLatestVersions([]AppVersion{{Name: "HAProxy", OldVersion: "3.0.11-1+deb13u5"}})
	if _, _, _, found, _ := healthdb.GetJSON("redmine", statKey); found {
		t.Fatal("issue still open although every published fix is installed")
	}
	if len(alarms) != 1 {
		t.Errorf("got %d alarms, want none for CVEs without a fix", len(alarms))
	}
}

func TestAptFromOrigin(t *testing.T) {
	origins := parseAptOrigins(`Package files:
 100 /var/lib/dpkg/status
     release a=now
 500 http://deb.debian.org/debian-security bookworm-security/main amd64 Packages
     release v=12,o=Debian,a=stable-security,n=bookworm-security,l=Debian-Security,c=main,b=amd64
     origin deb.debian.org
 500 http://deb.debian.org/debian bookworm/main amd64 Packages
     release v=12.15,o=Debian,a=stable,n=bookworm,l=Debian,c=main,b=amd64
     origin deb.debian.org
 500 https://packages.sury.org/php bookworm/main amd64 Packages
     release o=deb.sury.org,a=bookworm,n=bookworm,l=deb.sury.org,c=main,b=amd64
     origin packages.sury.org
Pinned packages:
`)

	cases := []struct {
		name, policy string
		want         bool
	}{
		{"installed from Debian security", `haproxy:
  Installed: 2.6.12-1+deb12u4
  Candidate: 2.6.12-1+deb12u4
  Version table:
 *** 2.6.12-1+deb12u4 500
        500 http://deb.debian.org/debian-security bookworm-security/main amd64 Packages
        100 /var/lib/dpkg/status
     2.6.12-1+deb12u1 500
        500 http://deb.debian.org/debian bookworm/main amd64 Packages
`, true},
		{"installed from sury", `php8.3-cli:
  Installed: 8.3.38-1+debsuryorg12.1+1
  Candidate: 8.3.38-1+debsuryorg12.1+1
  Version table:
 *** 8.3.38-1+debsuryorg12.1+1 500
        500 https://packages.sury.org/php bookworm/main amd64 Packages
        100 /var/lib/dpkg/status
`, false},
		{"superseded Debian build, update pending", `haproxy:
  Installed: 2.6.12-1+deb12u3
  Candidate: 2.6.12-1+deb12u4
  Version table:
     2.6.12-1+deb12u4 500
        500 http://deb.debian.org/debian-security bookworm-security/main amd64 Packages
 *** 2.6.12-1+deb12u3 100
        100 /var/lib/dpkg/status
`, true},
		{"local build nothing replaces", `haproxy:
  Installed: 2.6.12-1+local1
  Candidate: 2.6.12-1+local1
  Version table:
 *** 2.6.12-1+local1 100
        100 /var/lib/dpkg/status
     2.6.12-1+deb12u4 500
        500 http://deb.debian.org/debian-security bookworm-security/main amd64 Packages
`, false},
	}
	for _, c := range cases {
		if got := aptFromOrigin(c.policy, origins, "Debian"); got != c.want {
			t.Errorf("%s: got %v, want %v", c.name, got, c.want)
		}
	}
}

func TestCVSS3BaseScore(t *testing.T) {
	for vector, want := range map[string]float64{
		"CVSS:3.1/AV:N/AC:L/PR:N/UI:N/S:U/C:N/I:H/A:H": 9.1,
		"CVSS:3.1/AV:N/AC:L/PR:N/UI:N/S:U/C:N/I:N/A:H": 7.5,
		"CVSS:3.1/AV:N/AC:L/PR:N/UI:R/S:C/C:L/I:L/A:N": 6.1,
		"CVSS:3.0/AV:L/AC:L/PR:L/UI:N/S:U/C:H/I:H/A:H": 7.8,
		"CVSS:3.1/AV:N/AC:H/PR:H/UI:R/S:U/C:N/I:N/A:N": 0,
	} {
		if got, ok := cvss3BaseScore(vector); !ok || got != want {
			t.Errorf("%s: got %v (ok=%v), want %v", vector, got, ok, want)
		}
	}
	if _, ok := cvss3BaseScore("CVSS:4.0/AV:N/AC:L/AT:N/PR:N/UI:N/VC:H/VI:H/VA:H/SC:N/SI:N/SA:N"); ok {
		t.Error("CVSS v4 vector scored as v3")
	}
}
