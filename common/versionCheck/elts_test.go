//go:build linux

package common

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"strings"
	"sync/atomic"
	"testing"

	monocommon "github.com/monobilisim/monokit/common"
	"github.com/monobilisim/monokit/common/healthdb"
)

const testELAList = `[17 Dec 2026] ELA-1944-1 php7.3 - security update
	{CVE-2024-8928 CVE-2026-128988}
	[buster] - php7.3 7.3.31-1~deb10u18
[17 Dec 2026] ELA-1943-1 php7.4 - security update
	{CVE-2026-150185}
	[bullseye] - php7.4 7.4.33-1+deb11u16
[21 Oct 2026] ELA-1854-1 php7.3 - security update
	{CVE-2026-109618}
	[buster] - php7.3 7.3.31-1~deb10u16
`

const eltsPolicyOrigins = `Package files:
 100 /var/lib/dpkg/status
     release a=now
 500 http://deb.freexian.com/extended-lts buster/main amd64 Packages
     release v=10,o=Freexian,a=buster,n=buster,l=Freexian-Extended-LTS,c=main,b=amd64
     origin deb.freexian.com
 500 http://deb.freexian.com/php buster/main amd64 Packages
     release o=Freexian,a=buster,n=buster,l=Freexian-PHP,c=main,b=amd64
     origin deb.freexian.com
 500 http://archive.debian.org/debian-security buster/updates/main amd64 Packages
     release v=10,o=Debian,a=oldoldstable,n=buster,l=Debian-Security,c=main,b=amd64
     origin archive.debian.org
`

func TestSetDistro_ExtendedLTS(t *testing.T) {
	buster := distroFor("debian", "10", "10 (buster)")
	origins := parseAptOrigins(eltsPolicyOrigins)
	policy := func(version, source string) string {
		return fmt.Sprintf(`pkg:
  Installed: %[1]s
  Candidate: %[1]s
  Version table:
 *** %[1]s 500
        500 %[2]s amd64 Packages
        100 /var/lib/dpkg/status
`, version, source)
	}
	const (
		elts   = "http://deb.freexian.com/extended-lts buster/main"
		php    = "http://deb.freexian.com/php buster/main"
		debian = "http://archive.debian.org/debian-security buster/updates/main"
	)
	debianOnly := map[string]string{debian + " amd64 Packages": "Debian"}

	for _, c := range []struct {
		name, policy string
		origins      map[string]string
		want         bool
		wantRelease  string
	}{
		{"Extended LTS build", policy("7.3.31-1~deb10u18", elts), origins, true, "buster"},
		{"Debian build on an Extended LTS host", policy("7.3.31-1~deb10u7", debian), origins, true, "buster"},
		{"Debian build without Extended LTS", policy("7.3.31-1~deb10u7", debian), debianOnly, true, ""},
		{"another Freexian archive", policy("8.3.1-1", php), origins, false, ""},
	} {
		pkg := &installedPackage{}
		if got := pkg.setDistro(buster, c.policy, c.origins); got != c.want || pkg.ELTSRelease != c.wantRelease {
			t.Errorf("%s: got %v with release %q, want %v with %q", c.name, got, pkg.ELTSRelease, c.want, c.wantRelease)
		}
		if (pkg.Ecosystem == "Debian:10") != c.want {
			t.Errorf("%s: ecosystem %q", c.name, pkg.Ecosystem)
		}
	}
}

func TestParseELAList(t *testing.T) {
	fixes, err := parseELAList(strings.NewReader(testELAList), "buster", "php7.3")
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]string{
		"CVE-2024-8928":   "7.3.31-1~deb10u18",
		"CVE-2026-128988": "7.3.31-1~deb10u18",
		"CVE-2026-109618": "7.3.31-1~deb10u16",
	}
	if fmt.Sprint(fixes) != fmt.Sprint(want) {
		t.Errorf("got %v, want %v", fixes, want)
	}
	if _, err := parseELAList(strings.NewReader("<html>try again later</html>"), "buster", "php7.3"); err == nil {
		t.Error("a page that is not the advisory list must be an error, not an empty list")
	}
}

func TestApplyELAFixes(t *testing.T) {
	pkg := &installedPackage{Version: "7.3.31-1~deb10u16"}
	fixes, _ := parseELAList(strings.NewReader(testELAList), "buster", "php7.3")
	// OSV knows no Extended LTS fixes: it calls these unfixed.
	unfixed := []CVEItem{{ID: "CVE-2026-109618"}, {ID: "CVE-2026-128988", Score: 8.1, Severity: "HIGH"}, {ID: "CVE-2017-7272"}}

	gotFixable, gotUnfixed := applyELAFixes(pkg, fixes, nil, unfixed)
	if len(gotFixable) != 2 || gotFixable[0].ID != "CVE-2026-128988" || gotFixable[0].Score != 8.1 ||
		gotFixable[1].ID != "CVE-2024-8928" || gotFixable[1].FixedVersion != "7.3.31-1~deb10u18" {
		t.Errorf("fixable = %+v", gotFixable)
	}
	if len(gotUnfixed) != 1 || gotUnfixed[0].ID != "CVE-2017-7272" {
		t.Errorf("unfixed = %+v", gotUnfixed)
	}
}

func TestCompareDebianVersions(t *testing.T) {
	_, dpkgErr := exec.LookPath("dpkg")
	for _, c := range []struct {
		a, b string
		want int
	}{
		{"7.3.31-1~deb10u17", "7.3.31-1~deb10u18", -1},
		{"7.3.31-1~deb10u9", "7.3.31-1~deb10u10", -1},
		{"7.3.31-1~deb10u18", "7.3.31-1", -1},
		{"1.14.2-2", "1.14.2-2+deb10u1", -1},
		{"5:5.0.14-1+deb10u5", "5:5.0.14-1+deb10u5", 0},
		{"1:1.0-1", "2.0-1", 1},
		{"2.4.59-1~deb10u1", "2.4.38-3+deb10u10", 1},
		{"1.0a-1", "1.0+b-1", -1},
		{"1.0", "1.0-0", 0},
	} {
		if got := compareDebianVersions(c.a, c.b); got != c.want {
			t.Errorf("compareDebianVersions(%q, %q) = %d, want %d", c.a, c.b, got, c.want)
		}
		if got := compareDebianVersions(c.b, c.a); got != -c.want {
			t.Errorf("compareDebianVersions(%q, %q) = %d, want %d", c.b, c.a, got, -c.want)
		}
		if dpkgErr == nil {
			op := map[int]string{-1: "lt", 0: "eq", 1: "gt"}[c.want]
			if exec.Command("dpkg", "--compare-versions", c.a, op, c.b).Run() != nil {
				t.Errorf("dpkg disagrees that %s %s %s", c.a, op, c.b)
			}
		}
	}
}

// An up-to-date Extended LTS package opens nothing and closes an issue the
// upstream comparison opened earlier; an outdated one opens an issue naming
// the Extended LTS package. An unreachable advisory list changes nothing.
func TestCheckLatestVersions_ExtendedLTSPackage(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("as root healthdb uses the system database")
	}

	const key = "php_eol"
	statKey, issueKey := "cve_"+key+":redmine:stat", "cve_"+key+":redmine:issue"
	cleanup := func() {
		_ = healthdb.Delete("cve_alarm", key)
		_ = healthdb.Delete("redmine", statKey)
		_ = healthdb.Delete("redmine", issueKey)
	}
	cleanup()
	defer cleanup()

	serve := func(h http.HandlerFunc) string {
		srv := httptest.NewServer(h)
		t.Cleanup(srv.Close)
		return srv.URL
	}
	var elaDown atomic.Bool
	var created, alarms atomic.Int32
	var subject atomic.Value
	ela := serve(func(w http.ResponseWriter, r *http.Request) {
		if elaDown.Load() {
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		w.Write([]byte(testELAList))
	})
	osv := serve(func(w http.ResponseWriter, r *http.Request) { w.Write([]byte(`{}`)) })
	nvd := serve(func(w http.ResponseWriter, r *http.Request) { w.Write([]byte(`{"totalResults": 0}`)) })
	eol := serve(func(w http.ResponseWriter, r *http.Request) {
		t.Error("upstream releases were queried for an Extended LTS package")
	})
	webhook := serve(func(w http.ResponseWriter, r *http.Request) {
		alarms.Add(1)
		w.Write([]byte(`{"result":"success"}`))
	})
	redmine := serve(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == "GET" && strings.HasPrefix(r.URL.Path, "/issues.json"):
			w.Write([]byte(`{"issues": []}`))
		case r.Method == "POST" && r.URL.Path == "/issues.json":
			b := make([]byte, 4096)
			n, _ := r.Body.Read(b)
			subject.Store(string(b[:n]))
			created.Add(1)
			w.WriteHeader(http.StatusCreated)
			w.Write([]byte(`{"issue": {"id": 99999}}`))
		default:
			w.Write([]byte(`{}`))
		}
	})

	oldEOL, oldOSV, oldNVD, oldELA, oldLookup := eolAPIBase, osvAPIBase, nvdAPIBase, elaListURL, lookupPackage
	oldAlarm, oldRedmine := monocommon.Config.Alarm, monocommon.Config.Redmine
	oldIdent, oldCfg := monocommon.Config.Identifier, VersionCheckConfig.CVE
	defer func() {
		eolAPIBase, osvAPIBase, nvdAPIBase, elaListURL, lookupPackage = oldEOL, oldOSV, oldNVD, oldELA, oldLookup
		monocommon.Config.Alarm, monocommon.Config.Redmine = oldAlarm, oldRedmine
		monocommon.Config.Identifier, VersionCheckConfig.CVE = oldIdent, oldCfg
	}()
	eolAPIBase, osvAPIBase, nvdAPIBase, elaListURL = eol, osv, nvd, ela
	monocommon.Config.Identifier = "test-pbx"
	monocommon.Config.Alarm.Enabled = true
	monocommon.Config.Alarm.Webhook_urls = []string{webhook}
	monocommon.Config.Redmine.Enabled = true
	monocommon.Config.Redmine.Url = redmine
	monocommon.Config.Redmine.Display_url = redmine
	monocommon.Config.Redmine.Project_id = "test"
	monocommon.Config.Redmine.Api_key = "test-redmine-key"
	VersionCheckConfig.CVE.Disabled = false
	lookupPackage = func(appName, productSlug, version string) *installedPackage {
		return &installedPackage{Name: "php7.3-cli", Source: "php7.3", Version: version, Ecosystem: "Debian:10", ELTSRelease: "buster"}
	}
	issueOpen := func() bool {
		_, _, _, found, _ := healthdb.GetJSON("redmine", statKey)
		return found
	}

	CheckLatestVersions([]AppVersion{{Name: "PHP", OldVersion: "7.3.31-1~deb10u17"}})
	if created.Load() != 1 || alarms.Load() != 1 || !issueOpen() {
		t.Fatalf("outdated package: %d issues, %d alarms, want 1 each", created.Load(), alarms.Load())
	}
	if s := subject.Load().(string); !strings.Contains(s, "7.3.31-1~deb10u18, 2 CVE") {
		t.Errorf("issue should name the Extended LTS package and its 2 CVEs: %s", s)
	}

	elaDown.Store(true)
	CheckLatestVersions([]AppVersion{{Name: "PHP", OldVersion: "7.3.31-1~deb10u18"}})
	if !issueOpen() {
		t.Fatal("issue closed although the advisory list could not be read")
	}

	elaDown.Store(false)
	CheckLatestVersions([]AppVersion{{Name: "PHP", OldVersion: "7.3.31-1~deb10u18"}})
	if issueOpen() {
		t.Fatal("issue still open although the package is up to date")
	}
	if created.Load() != 1 || alarms.Load() != 1 {
		t.Errorf("up-to-date package: %d issues, %d alarms, want no new ones", created.Load(), alarms.Load())
	}
}

// NVD lists CVE-2024-3566 for PHP only when running on Windows.
func TestFetchCVEsForProduct_WindowsOnly(t *testing.T) {
	php := `{"cpeMatch": [{"vulnerable": true, "criteria": "cpe:2.3:a:php:php:*:*:*:*:*:*:*:*"}]}`
	os := func(cpe string) string {
		return `{"cpeMatch": [{"vulnerable": false, "criteria": "cpe:2.3:o:` + cpe + `:-:*:*:*:*:*:*:*"}]}`
	}
	cve := func(id string, configs ...string) string {
		return `{"cve": {"id": "` + id + `", "vulnStatus": "Analyzed", "configurations": [` + strings.Join(configs, ",") + `]}}`
	}
	and := func(nodes ...string) string {
		return `{"operator": "AND", "nodes": [` + strings.Join(nodes, ",") + `]}`
	}
	nvd := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprintf(w, `{"totalResults": 5, "vulnerabilities": [%s]}`, strings.Join([]string{
			cve("CVE-0000-0001", and(php, os("microsoft:windows"))),
			cve("CVE-0000-0002", and(php, os("linux:linux_kernel"))),
			cve("CVE-0000-0003", and(php, os("microsoft:windows")), `{"nodes": [`+php+`]}`),
			cve("CVE-0000-0004", `{"nodes": [`+php+`]}`),
			cve("CVE-0000-0005"),
		}, ","))
	}))
	defer nvd.Close()

	oldNVD, oldOS, oldCfg := nvdAPIBase, hostOS, VersionCheckConfig.CVE
	defer func() { nvdAPIBase, hostOS, VersionCheckConfig.CVE = oldNVD, oldOS, oldCfg }()
	nvdAPIBase = nvd.URL
	VersionCheckConfig.CVE.Disabled = false

	for goos, want := range map[string]int{"linux": 4, "windows": 5} {
		hostOS = goos
		res := fetchCVEsForProduct(nil, "php", "7.3.31")
		if res.Total != want || len(res.Items) != want {
			t.Errorf("%s: got %d CVEs (total %d), want %d", goos, len(res.Items), res.Total, want)
		}
		for _, item := range res.Items {
			if goos == "linux" && item.ID == "CVE-0000-0001" {
				t.Error("Windows-only CVE reported on Linux")
			}
		}
	}
}
