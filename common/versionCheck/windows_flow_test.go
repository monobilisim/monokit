//go:build linux

package common

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	monocommon "github.com/monobilisim/monokit/common"
	"github.com/monobilisim/monokit/common/healthdb"
)

// flowEnv fakes endoflife.date, NVD, Redmine and the alarm webhook.
type flowEnv struct {
	mu       sync.Mutex
	alarms   []string
	created  []string // subject + "\n" + description of created issues
	closed   int
	nvdURLs  []string
	nvdPages func(query string) (total int, all []string) // vulnerabilities JSON
	nvdFail  bool
	eol      map[string]string // product slug -> JSON
}

func newFlowEnv(t *testing.T) *flowEnv {
	t.Helper()
	if os.Geteuid() == 0 {
		t.Skip("as root healthdb uses the system database")
	}
	env := &flowEnv{eol: map[string]string{}}

	eol := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		slug := strings.TrimSuffix(strings.TrimPrefix(r.URL.Path, "/"), ".json")
		env.mu.Lock()
		body, ok := env.eol[slug]
		env.mu.Unlock()
		if !ok {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		w.Write([]byte(body))
	}))
	// NVD honours startIndex and serves two records per page.
	nvd := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		env.mu.Lock()
		env.nvdURLs = append(env.nvdURLs, r.URL.RawQuery)
		fail, pages := env.nvdFail, env.nvdPages
		env.mu.Unlock()
		if fail {
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		total, all := 0, []string(nil)
		if pages != nil {
			total, all = pages(r.URL.Query().Get("cpeName"))
		}
		start, _ := strconv.Atoi(r.URL.Query().Get("startIndex"))
		end := min(start+2, len(all))
		start = min(start, end)
		fmt.Fprintf(w, `{"totalResults":%d,"vulnerabilities":[%s]}`, total, strings.Join(all[start:end], ","))
	}))
	redmine := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == "GET" && strings.HasPrefix(r.URL.Path, "/issues.json"):
			w.Write([]byte(`{"issues": []}`))
		case r.Method == "POST" && r.URL.Path == "/issues.json":
			var p struct {
				Issue struct{ Subject, Description string } `json:"issue"`
			}
			_ = json.NewDecoder(r.Body).Decode(&p)
			env.mu.Lock()
			env.created = append(env.created, p.Issue.Subject+"\n"+p.Issue.Description)
			env.mu.Unlock()
			w.WriteHeader(http.StatusCreated)
			w.Write([]byte(`{"issue": {"id": 4242}}`))
		case r.Method == "PUT":
			env.mu.Lock()
			env.closed++
			env.mu.Unlock()
			w.Write([]byte(`{}`))
		default:
			w.Write([]byte(`{"issue": {"id": 4242, "status": {"id": 1}}}`))
		}
	}))
	webhook := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		var p struct {
			Text string `json:"text"`
		}
		_ = json.Unmarshal(b, &p)
		if p.Text == "" {
			p.Text = string(b)
		}
		env.mu.Lock()
		env.alarms = append(env.alarms, p.Text)
		env.mu.Unlock()
		w.Write([]byte(`{"result":"success"}`))
	}))

	oldEOL, oldNVD := eolAPIBase, nvdAPIBase
	oldAlarm, oldRedmine := monocommon.Config.Alarm, monocommon.Config.Redmine
	oldIdent, oldCfg, oldHost := monocommon.Config.Identifier, VersionCheckConfig.CVE, windowsHost
	eolAPIBase, nvdAPIBase = eol.URL, nvd.URL
	monocommon.Config.Identifier = "monolab-test"
	monocommon.Config.Alarm.Enabled = true
	monocommon.Config.Alarm.Webhook_urls = []string{webhook.URL}
	monocommon.Config.Redmine.Enabled = true
	monocommon.Config.Redmine.Url = redmine.URL
	monocommon.Config.Redmine.Display_url = redmine.URL
	monocommon.Config.Redmine.Project_id = "monolab"
	monocommon.Config.Redmine.Api_key = "test-redmine-key"
	VersionCheckConfig.CVE.Disabled = false
	VersionCheckConfig.CVE.MaxItems = 3
	t.Cleanup(func() {
		eol.Close()
		nvd.Close()
		redmine.Close()
		webhook.Close()
		eolAPIBase, nvdAPIBase = oldEOL, oldNVD
		monocommon.Config.Alarm, monocommon.Config.Redmine = oldAlarm, oldRedmine
		monocommon.Config.Identifier, VersionCheckConfig.CVE, windowsHost = oldIdent, oldCfg, oldHost
	})
	return env
}

func (env *flowEnv) snapshot() (alarms, created []string, closed int, nvdURLs []string) {
	env.mu.Lock()
	defer env.mu.Unlock()
	return append([]string(nil), env.alarms...), append([]string(nil), env.created...), env.closed, append([]string(nil), env.nvdURLs...)
}

func resetFlowState(t *testing.T, key string) {
	t.Helper()
	cleanup := func() {
		_ = healthdb.Delete("eol_alarm", key)
		_ = healthdb.Delete("redmine", "cve_"+key+":redmine:stat")
		_ = healthdb.Delete("redmine", "cve_"+key+":redmine:issue")
	}
	cleanup()
	t.Cleanup(cleanup)
}

// expireCheck makes the next run check again instead of waiting a day.
func expireCheck(t *testing.T, key string) {
	t.Helper()
	jsonStr, _, _, found, err := healthdb.GetJSON("eol_alarm", key)
	if err != nil || !found {
		t.Fatalf("no state for %s: %v", key, err)
	}
	var state map[string]any
	if err := json.Unmarshal([]byte(jsonStr), &state); err != nil {
		t.Fatal(err)
	}
	state["last_check_time"] = time.Time{}
	b, _ := json.Marshal(state)
	if err := healthdb.PutJSON("eol_alarm", key, string(b), nil, time.Now()); err != nil {
		t.Fatal(err)
	}
}

func nvdRecord(id string, score float64, summary, criteria, fixedIn string) string {
	sev := severityFromScore(score)
	return fmt.Sprintf(`{"cve":{"id":%q,"vulnStatus":"Analyzed",
		"descriptions":[{"lang":"en","value":%q}],
		"metrics":{"cvssMetricV31":[{"type":"Primary","cvssData":{"baseScore":%.1f,"baseSeverity":%q}}]},
		"configurations":[{"nodes":[{"cpeMatch":[{"vulnerable":true,"criteria":%q,"versionEndExcluding":%q}]}]}]}}`,
		id, summary, score, sev, criteria, fixedIn)
}

func TestCheckWindowsServer_AlarmsPerFixBuildAndClosesWhenPatched(t *testing.T) {
	env := newFlowEnv(t)
	resetFlowState(t, "windows_server_eol")
	env.eol["windows-server"] = `[{"cycle":"2025","latest":"10.0.26100","eol":"2034-11-14"}]`
	windowsHost = windowsHostInfo{IIS: true, RDP: true}

	const crit = "cpe:2.3:o:microsoft:windows_server_2025:*:*:*:*:*:*:x64:*"
	records := []string{
		nvdRecord("CVE-2026-0001", 9.8, "Windows HTTP.sys Remote Code Execution Vulnerability", crit, "10.0.26100.4061"),
		nvdRecord("CVE-2026-0002", 8.8, "Windows Remote Desktop Services Remote Code Execution Vulnerability", crit, "10.0.26100.4652"),
		nvdRecord("CVE-2026-0003", 7.8, "Windows Kernel Elevation of Privilege Vulnerability", crit, "10.0.26100.4652"),
		// Listed without a fixing build: no update closes it.
		`{"cve":{"id":"CVE-2013-3900","vulnStatus":"Analyzed","configurations":[{"nodes":[{"cpeMatch":[{"vulnerable":true,"criteria":"cpe:2.3:o:microsoft:windows_server_2025:-:*:*:*:*:*:*:*"}]}]}]}}`,
		nvdRecord("CVE-2026-0004", 5.5, "Windows Storage Information Disclosure Vulnerability", crit, "10.0.26100.4061"),
	}
	env.nvdPages = func(cpe string) (int, []string) {
		if strings.Contains(cpe, ":10.0.26100.1742:") {
			return len(records), records
		}
		return 1, records[3:4] // a patched build keeps only CVE-2013-3900
	}

	run := func(build string) {
		CheckLatestVersions([]AppVersion{{Name: "Windows Server 2025", OldVersion: build}})
	}

	run("10.0.26100.1742")
	alarms, created, closed, urls := env.snapshot()
	if len(urls) != 3 {
		t.Fatalf("NVD requests %d, want 3 pages: %v", len(urls), urls)
	}
	if !strings.Contains(urls[0], "cpe%3A2.3%3Ao%3Amicrosoft%3Awindows_server_2025%3A10.0.26100.1742") || !strings.Contains(urls[2], "startIndex=4") {
		t.Fatalf("unexpected NVD queries: %v", urls)
	}
	if len(alarms) != 1 {
		t.Fatalf("alarms %d, want 1: %v", len(alarms), alarms)
	}
	for _, want := range []string{
		"Update required: Windows Server 2025 build 10.0.26100.1742",
		"4 known CVEs are fixed in later builds (all of them by 10.0.26100.4652)",
		"IIS / HTTP.sys: 1, Remote Desktop: 1",
		"CVE-2026-0001 (9.8 CRITICAL)",
		"(+1 more)",
		"/issues/4242",
	} {
		if !strings.Contains(alarms[0], want) {
			t.Errorf("alarm lacks %q:\n%s", want, alarms[0])
		}
	}
	if strings.Contains(alarms[0], "CVE-2013-3900") {
		t.Error("CVE without a fixing build was reported")
	}
	if len(created) != 1 || !strings.Contains(created[0], "10.0.26100.1742 -> 10.0.26100.4652, 4 CVE") ||
		!strings.Contains(created[0], "| Düzeltildiği Sürüm |") || !strings.Contains(created[0], "**Çözüm:**") {
		t.Fatalf("issue not as expected: %v", created)
	}
	if closed != 0 {
		t.Fatalf("closed %d issues", closed)
	}

	// The same build is checked again only after a day.
	run("10.0.26100.1742")
	if alarms, _, _, urls := env.snapshot(); len(alarms) != 1 || len(urls) != 3 {
		t.Fatalf("rechecked within a day: %d alarms, %d NVD requests", len(alarms), len(urls))
	}

	// A day later, nothing new: no second alarm for the same fixing build.
	expireCheck(t, "windows_server_eol")
	run("10.0.26100.1742")
	if alarms, _, _, _ := env.snapshot(); len(alarms) != 1 {
		t.Fatalf("alarmed again for the same fixing build: %v", alarms)
	}

	// Patched: the issue closes, without a chat alarm.
	run("10.0.26100.4652")
	alarms, created, closed, _ = env.snapshot()
	if len(alarms) != 1 || len(created) != 1 || closed != 1 {
		t.Fatalf("after patching: %d alarms, %d created, %d closed", len(alarms), len(created), closed)
	}
}

func TestCheckWindowsServer_NVDFailureRetriesAndEOLAlarmsOnce(t *testing.T) {
	env := newFlowEnv(t)
	resetFlowState(t, "windows_server_eol")
	env.eol["windows-server"] = `[{"cycle":"23h2-ac","latest":"10.0.25398","eol":"2026-05-12","support":"2026-05-12"}]`
	env.nvdFail = true

	run := func() {
		CheckLatestVersions([]AppVersion{{Name: "Windows Server 23H2", OldVersion: "10.0.25398.1000"}})
	}

	// NVD down: no alarm and no state, so the next run retries.
	run()
	if alarms, _, _, _ := env.snapshot(); len(alarms) != 0 {
		t.Fatalf("alarmed without the CVE list: %v", alarms)
	}
	if _, _, _, found, _ := healthdb.GetJSON("eol_alarm", "windows_server_eol"); found {
		t.Fatal("state saved although NVD failed")
	}

	env.mu.Lock()
	env.nvdFail = false
	env.mu.Unlock()
	run()
	alarms, created, _, urls := env.snapshot()
	if !strings.Contains(urls[len(urls)-1], "windows_server_2022_23h2%3A10.0.25398.1000") {
		t.Fatalf("unexpected NVD query %s", urls[len(urls)-1])
	}
	if len(alarms) != 1 || !strings.Contains(alarms[0], "End of life: Windows Server 23H2 23h2-ac reached end of support on 2026-05-12") {
		t.Fatalf("want one EOL alarm, got %v", alarms)
	}
	if len(created) != 0 {
		t.Fatalf("issue opened without CVEs: %v", created)
	}

	expireCheck(t, "windows_server_eol")
	run()
	if alarms, _, _, _ := env.snapshot(); len(alarms) != 1 {
		t.Fatalf("EOL alarmed again: %v", alarms)
	}
}

const oracleCycles = `[
	{"cycle":"23","releaseLabel":"26ai","latest":"23.26.4","eol":"2031-12-31","extendedSupport":true},
	{"cycle":"19","releaseLabel":"19c","latest":"19.33","eol":"2029-12-31","extendedSupport":"2032-12-31"},
	{"cycle":"12.1","releaseLabel":"12c Release 1","latest":"12.1.0.2","eol":"2018-07-31","extendedSupport":"2022-07-31"}
]`

func TestCheckLatestVersions_OracleEOLAlarmsOnceWithCVEs(t *testing.T) {
	env := newFlowEnv(t)
	resetFlowState(t, "oracle_oradb12home1_eol")
	env.eol["oracle-database"] = oracleCycles
	env.nvdPages = func(cpe string) (int, []string) {
		if cpe != "cpe:2.3:a:oracle:database_server:12.1.0.2:*:*:*:*:*:*:*" {
			return 0, nil
		}
		return 2, []string{
			nvdRecord("CVE-2021-2351", 8.3, "Oracle Net vulnerability", "cpe:2.3:a:oracle:database_server:12.1.0.2:*:*:*:*:*:*:*", ""),
			nvdRecord("CVE-2020-2735", 4.5, "Oracle Spatial vulnerability", "cpe:2.3:a:oracle:database_server:12.1.0.2:*:*:*:*:*:*:*", ""),
		}
	}
	app := AppVersion{Name: "Oracle Database (OraDB12Home1)", OldVersion: "12.1.0.2.0"}

	CheckLatestVersions([]AppVersion{app})
	alarms, created, _, _ := env.snapshot()
	if len(alarms) != 1 {
		t.Fatalf("alarms %d, want 1: %v", len(alarms), alarms)
	}
	for _, want := range []string{
		"End of life: Oracle Database (OraDB12Home1) 12.1.0.2.0: 12c Release 1 reached end of support on 2018-07-31 (extended support ended 2022-07-31); the newest supported release is 23.26.4",
		"CVEs (2 total: 1 HIGH, 1 MEDIUM)",
		"CVE-2021-2351",
	} {
		if !strings.Contains(alarms[0], want) {
			t.Errorf("alarm lacks %q:\n%s", want, alarms[0])
		}
	}
	if len(created) != 1 || !strings.Contains(created[0], "Oracle Database (OraDB12Home1) güvenlik güncellemesi gerekli (12.1.0.2.0 -> 23.26.4, 2 CVE)") {
		t.Fatalf("issue not as expected: %v", created)
	}

	expireCheck(t, "oracle_oradb12home1_eol")
	CheckLatestVersions([]AppVersion{app})
	if alarms, created, closed, _ := env.snapshot(); len(alarms) != 1 || len(created) != 1 || closed != 0 {
		t.Fatalf("second run: %d alarms, %d created, %d closed", len(alarms), len(created), closed)
	}
}

func TestCheckLatestVersions_SQLServerUsesGDRTrackAndFixBuilds(t *testing.T) {
	env := newFlowEnv(t)
	resetFlowState(t, "mssql_sqlexpress_eol")
	env.eol["mssqlserver"] = `[
		{"cycle":"17.0","releaseLabel":"2025","latest":"17.0.5075.4 CU11+GDR","latestGdr":"17.0.1165.4","eol":"2036-01-06"},
		{"cycle":"16.0","releaseLabel":"2022 '__CODENAME__'","latest":"16.0.4335.5 CU28+GDR","latestGdr":"16.0.1230.4","eol":"2033-01-11"}
	]`
	const crit = "cpe:2.3:a:microsoft:sql_server_2025:*:*:*:*:*:*:x64:*"
	env.nvdPages = func(cpe string) (int, []string) {
		if cpe != "cpe:2.3:a:microsoft:sql_server_2025:17.0.1000.7:*:*:*:*:*:*:*" {
			return 0, nil
		}
		return 1, []string{nvdRecord("CVE-2026-1001", 8.8, "SQL Server Remote Code Execution Vulnerability", crit, "17.0.1050.2")}
	}

	CheckLatestVersions([]AppVersion{{Name: "SQL Server (SQLEXPRESS)", OldVersion: "17.0.1000.7"}})
	alarms, created, _, _ := env.snapshot()
	if len(alarms) != 1 || !strings.Contains(alarms[0], "Update required: SQL Server (SQLEXPRESS) version 17.0.1165.4 is out (you have 17.0.1000.7)") {
		t.Fatalf("want one GDR update alarm, got %v", alarms)
	}
	if len(created) != 1 || !strings.Contains(created[0], "| [CVE-2026-1001](https://nvd.nist.gov/vuln/detail/CVE-2026-1001) | 8.8 | HIGH | 17.0.1050.2 |") {
		t.Fatalf("issue lacks the fixing build: %v", created)
	}

	// Moving to the latest GDR closes the issue.
	CheckLatestVersions([]AppVersion{{Name: "SQL Server (SQLEXPRESS)", OldVersion: "17.0.1000.7", NewVersion: "17.0.1165.4"}})
	if alarms, _, closed, _ := env.snapshot(); len(alarms) != 1 || closed != 1 {
		t.Fatalf("after updating: %d alarms, %d closed", len(alarms), closed)
	}
}

func TestFetchNVDAll_StopsWhenStartIndexIsIgnored(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("as root healthdb uses the system database")
	}
	requests := 0
	nvd := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests++
		w.Write([]byte(`{"totalResults":5,"vulnerabilities":[{"cve":{"id":"CVE-1"}},{"cve":{"id":"CVE-2"}}]}`))
	}))
	defer nvd.Close()
	old, oldCfg := nvdAPIBase, VersionCheckConfig.CVE
	nvdAPIBase = nvd.URL
	VersionCheckConfig.CVE.Disabled = false
	defer func() { nvdAPIBase, VersionCheckConfig.CVE = old, oldCfg }()

	res := fetchNVDAll(nil, "o", "microsoft:windows_server_2025", "10.0.26100.1742")
	if requests != 2 || len(res.Items) != 2 || !res.Incomplete {
		t.Fatalf("requests %d, items %d, incomplete %v", requests, len(res.Items), res.Incomplete)
	}
}
