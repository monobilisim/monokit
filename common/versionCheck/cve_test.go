//go:build linux

package common

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"testing"

	monocommon "github.com/monobilisim/monokit/common"
	"github.com/monobilisim/monokit/common/healthdb"
)

func TestNormalizeVersionForCPE(t *testing.T) {
	tests := []struct {
		in   string
		want string
	}{
		{"7.2.4", "7.2.4"},
		{"v1.24.0", "1.24.0"},
		{"2.6.12-1+deb12u3", "2.6.12"},
		{"17.0.10+7", "17.0.10"},
		{"26.7.4_1", "26.7.4"},
		{"16.4-1.pgdg120+1", "16.4"},
		{"  v2.8.1  ", "2.8.1"},
		{"latest", ""},
		{"", ""},
	}

	for _, tc := range tests {
		if got := normalizeVersionForCPE(tc.in); got != tc.want {
			t.Errorf("normalizeVersionForCPE(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}
}

func TestFetchCVEsForProduct_ParsingDedupeSortAndAPIKey(t *testing.T) {
	var seenCPEs []string
	var seenAPIKey string

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seenAPIKey = r.Header.Get("apiKey")
		cpe := r.URL.Query().Get("cpeName")
		seenCPEs = append(seenCPEs, cpe)

		if strings.Contains(cpe, "f5:nginx") {
			w.Write([]byte(`{
				"totalResults": 3,
				"vulnerabilities": [
					{
						"cve": {
							"id": "CVE-2024-1001",
							"vulnStatus": "Analyzed",
							"metrics": {
								"cvssMetricV31": [
									{"type": "Secondary", "cvssData": {"baseScore": 5.0, "baseSeverity": "MEDIUM"}},
									{"type": "Primary", "cvssData": {"baseScore": 7.5, "baseSeverity": "HIGH"}}
								]
							}
						}
					},
					{
						"cve": {
							"id": "CVE-2024-9999",
							"vulnStatus": "Rejected",
							"metrics": {
								"cvssMetricV31": [
									{"type": "Primary", "cvssData": {"baseScore": 9.8, "baseSeverity": "CRITICAL"}}
								]
							}
						}
					},
					{
						"cve": {
							"id": "CVE-2024-1002",
							"vulnStatus": "Modified",
							"metrics": {
								"cvssMetricV40": [
									{"type": "Primary", "cvssData": {"baseScore": 9.3, "baseSeverity": "CRITICAL"}}
								]
							}
						}
					}
				]
			}`))
			return
		}

		// Second CPE (nginx:nginx) returns duplicate CVE-2024-1001 with lower score + a v2-only CVE
		w.Write([]byte(`{
			"totalResults": 2,
			"vulnerabilities": [
				{
					"cve": {
						"id": "CVE-2024-1001",
						"vulnStatus": "Analyzed",
						"metrics": {
							"cvssMetricV30": [
								{"type": "Primary", "cvssData": {"baseScore": 6.1, "baseSeverity": "MEDIUM"}}
							]
						}
					}
				},
				{
					"cve": {
						"id": "CVE-2024-0500",
						"vulnStatus": "Analyzed",
						"metrics": {
							"cvssMetricV2": [
								{"type": "Primary", "baseSeverity": "MEDIUM", "cvssData": {"baseScore": 4.3}}
							]
						}
					}
				}
			]
		}`))
	}))
	defer srv.Close()

	oldBase := nvdAPIBase
	oldCfg := VersionCheckConfig.CVE
	nvdAPIBase = srv.URL
	VersionCheckConfig.CVE.Disabled = false
	VersionCheckConfig.CVE.APIKey = "test-secret-key"
	defer func() {
		nvdAPIBase = oldBase
		VersionCheckConfig.CVE = oldCfg
	}()

	res := fetchCVEsForProduct(srv.Client(), "nginx", "1.24.0-1+deb12u1")

	if seenAPIKey != "test-secret-key" {
		t.Fatalf("apiKey header = %q, want %q", seenAPIKey, "test-secret-key")
	}
	if len(seenCPEs) != 2 {
		t.Fatalf("queried %d CPEs, want 2: %v", len(seenCPEs), seenCPEs)
	}
	if len(res.Items) != 3 {
		t.Fatalf("got %d items, want 3 (Rejected filtered, duplicate merged): %+v", len(res.Items), res.Items)
	}
	if res.Items[0].ID != "CVE-2024-1002" || res.Items[0].Score != 9.3 || res.Items[0].Severity != "CRITICAL" {
		t.Fatalf("unexpected first item: %+v", res.Items[0])
	}
	if res.Items[1].ID != "CVE-2024-1001" || res.Items[1].Score != 7.5 || res.Items[1].Severity != "HIGH" {
		t.Fatalf("unexpected second item (Primary v3.1 score should win): %+v", res.Items[1])
	}
	if res.Items[2].ID != "CVE-2024-0500" || res.Items[2].Score != 4.3 || res.Items[2].Severity != "MEDIUM" {
		t.Fatalf("unexpected third item: %+v", res.Items[2])
	}
}

func TestFetchCVEsForProduct_DisabledAndErrorHandling(t *testing.T) {
	calls := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls++
		w.WriteHeader(http.StatusTooManyRequests)
	}))
	defer srv.Close()

	oldBase := nvdAPIBase
	oldCfg := VersionCheckConfig.CVE
	nvdAPIBase = srv.URL
	defer func() {
		nvdAPIBase = oldBase
		VersionCheckConfig.CVE = oldCfg
	}()

	VersionCheckConfig.CVE.Disabled = true
	res := fetchCVEsForProduct(srv.Client(), "redis", "7.2.4")
	if len(res.Items) != 0 || calls != 0 {
		t.Fatalf("expected no HTTP calls when disabled, got calls=%d items=%d", calls, len(res.Items))
	}

	VersionCheckConfig.CVE.Disabled = false
	res = fetchCVEsForProduct(srv.Client(), "redis", "7.2.4")
	if len(res.Items) != 0 || calls != 1 {
		t.Fatalf("expected graceful empty result on 429, got calls=%d items=%d", calls, len(res.Items))
	}
}

func TestFormatCVEAlarmSection(t *testing.T) {
	if got := formatCVEAlarmSection(CVEResult{}, 5); got != "" {
		t.Fatalf("expected empty string for empty result, got %q", got)
	}

	res := CVEResult{
		Total: 7,
		Items: []CVEItem{
			{ID: "CVE-2024-0001", Score: 9.8, Severity: "CRITICAL"},
			{ID: "CVE-2024-0002", Score: 8.8, Severity: "HIGH"},
			{ID: "CVE-2024-0003", Score: 7.5, Severity: "HIGH"},
			{ID: "CVE-2024-0004", Score: 5.3, Severity: "MEDIUM"},
		},
	}

	formatted := formatCVEAlarmSection(res, 2)
	for _, want := range []string{
		"CVEs (7 total: 1 CRITICAL, 2 HIGH, 1 MEDIUM):",
		"- CVE-2024-0001 (9.8 CRITICAL) https://nvd.nist.gov/vuln/detail/CVE-2024-0001",
		"- CVE-2024-0002 (8.8 HIGH) https://nvd.nist.gov/vuln/detail/CVE-2024-0002",
		"(+5 more)",
	} {
		if !strings.Contains(formatted, want) {
			t.Errorf("formatted output missing %q:\n%s", want, formatted)
		}
	}
	if strings.Contains(formatted, "CVE-2024-0003") {
		t.Errorf("expected truncation at maxItems=2, got:\n%s", formatted)
	}
}

func TestCheckLatestVersions_IncludesCVEsAndSurvivesNVDFailure(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("as root healthdb uses the system database")
	}

	for _, key := range []string{"redis_eol", "postgresql_eol"} {
		if err := healthdb.Delete("eol_alarm", key); err != nil {
			t.Fatal(err)
		}
	}

	eol := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case strings.HasSuffix(r.URL.Path, "/redis.json"):
			w.Write([]byte(`[{"cycle":"7.2","latest":"7.2.6"}]`))
		case strings.HasSuffix(r.URL.Path, "/postgresql.json"):
			w.Write([]byte(`[{"cycle":"16","latest":"16.6"}]`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer eol.Close()

	nvd := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.Contains(r.URL.RawQuery, "redis") {
			w.Write([]byte(`{
				"totalResults": 1,
				"vulnerabilities": [{
					"cve": {
						"id": "CVE-2024-46981",
						"vulnStatus": "Analyzed",
						"metrics": {
							"cvssMetricV31": [{"type": "Primary", "cvssData": {"baseScore": 9.8, "baseSeverity": "CRITICAL"}}]
						}
					}
				}]
			}`))
			return
		}
		w.WriteHeader(http.StatusServiceUnavailable)
	}))
	defer nvd.Close()

	var mu sync.Mutex
	var bodies []string
	webhook := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		mu.Lock()
		bodies = append(bodies, string(b))
		mu.Unlock()
		w.Write([]byte(`{"result":"success"}`))
	}))
	defer webhook.Close()

	oldEOL, oldNVD, oldAlarm, oldCfg := eolAPIBase, nvdAPIBase, monocommon.Config.Alarm, VersionCheckConfig.CVE
	eolAPIBase = eol.URL
	nvdAPIBase = nvd.URL
	VersionCheckConfig.CVE.Disabled = false
	monocommon.Config.Alarm.Enabled = true
	monocommon.Config.Alarm.Webhook_urls = []string{webhook.URL}
	defer func() {
		eolAPIBase = oldEOL
		nvdAPIBase = oldNVD
		monocommon.Config.Alarm = oldAlarm
		VersionCheckConfig.CVE = oldCfg
	}()

	CheckLatestVersions([]AppVersion{
		{Name: "Redis", OldVersion: "7.2.4"},
		{Name: "PostgreSQL", OldVersion: "16.4"},
	})

	mu.Lock()
	defer mu.Unlock()
	if len(bodies) != 2 {
		t.Fatalf("got %d webhook payloads, want 2: %v", len(bodies), bodies)
	}

	joined := strings.Join(bodies, "\n---\n")
	if !strings.Contains(joined, "Update required: Redis version 7.2.6 is out (you have 7.2.4)") {
		t.Errorf("missing Redis upgrade alarm in:\n%s", joined)
	}
	if !strings.Contains(joined, "CVE-2024-46981 (9.8 CRITICAL)") {
		t.Errorf("missing Redis CVE enrichment in:\n%s", joined)
	}
	if !strings.Contains(joined, "Update required: PostgreSQL version 16.6 is out (you have 16.4)") {
		t.Errorf("missing PostgreSQL upgrade alarm when NVD returned 503:\n%s", joined)
	}
}

func TestFormatCVERedmineSubjectAndDescription(t *testing.T) {
	subject := formatCVERedmineSubject("monolab-test", "Redis", "7.2.4", "7.2.17", 8)
	for _, want := range []string{"monolab-test", "Redis", "7.2.4 -> 7.2.17", "8 CVE"} {
		if !strings.Contains(subject, want) {
			t.Errorf("subject %q missing %q", subject, want)
		}
	}

	items := make([]CVEItem, 0, 8)
	for i := 1; i <= 8; i++ {
		items = append(items, CVEItem{
			ID:       fmt.Sprintf("CVE-2025-000%d", i),
			Score:    10.0 - float64(i)*0.5,
			Severity: "HIGH",
		})
	}
	res := CVEResult{Items: items, Total: 8}

	desc := formatCVERedmineDescription("monolab-test", "Redis", "7.2.4", "7.2.17", res)
	for _, want := range []string{
		"**Sunucu:** monolab-test",
		"**Uygulama:** Redis",
		"**Mevcut Sürüm:** 7.2.4",
		"**Güncel Sürüm:** 7.2.17",
		"**Özet:** 8 CVE (8 HIGH)",
		"[CVE-2025-0001](https://nvd.nist.gov/vuln/detail/CVE-2025-0001)",
		"[CVE-2025-0008](https://nvd.nist.gov/vuln/detail/CVE-2025-0008)",
	} {
		if !strings.Contains(desc, want) {
			t.Errorf("description missing %q:\n%s", want, desc)
		}
	}
}

func TestCheckLatestVersions_OpensRedmineIssueOnlyWhenCVEsExist(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("as root healthdb uses the system database")
	}

	cleanupKeys := func() {
		for _, key := range []string{"redis_eol", "docker-engine_eol"} {
			_ = healthdb.Delete("eol_alarm", key)
			_ = healthdb.Delete("redmine", "cve_"+key+":redmine:stat")
			_ = healthdb.Delete("redmine", "cve_"+key+":redmine:issue")
		}
	}
	cleanupKeys()
	defer cleanupKeys()

	eol := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case strings.HasSuffix(r.URL.Path, "/redis.json"):
			w.Write([]byte(`[{"cycle":"7.2","latest":"7.2.17"}]`))
		case strings.HasSuffix(r.URL.Path, "/docker-engine.json"):
			w.Write([]byte(`[{"cycle":"28","latest":"28.5.2"}]`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer eol.Close()

	nvd := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.Contains(r.URL.RawQuery, "redis") {
			w.Write([]byte(`{
				"totalResults": 6,
				"vulnerabilities": [
					{"cve": {"id": "CVE-2025-0001", "vulnStatus": "Analyzed", "metrics": {"cvssMetricV31": [{"type": "Primary", "cvssData": {"baseScore": 9.8, "baseSeverity": "CRITICAL"}}]}}},
					{"cve": {"id": "CVE-2025-0002", "vulnStatus": "Analyzed", "metrics": {"cvssMetricV31": [{"type": "Primary", "cvssData": {"baseScore": 8.8, "baseSeverity": "HIGH"}}]}}},
					{"cve": {"id": "CVE-2025-0003", "vulnStatus": "Analyzed", "metrics": {"cvssMetricV31": [{"type": "Primary", "cvssData": {"baseScore": 8.1, "baseSeverity": "HIGH"}}]}}},
					{"cve": {"id": "CVE-2025-0004", "vulnStatus": "Analyzed", "metrics": {"cvssMetricV31": [{"type": "Primary", "cvssData": {"baseScore": 7.5, "baseSeverity": "HIGH"}}]}}},
					{"cve": {"id": "CVE-2025-0005", "vulnStatus": "Analyzed", "metrics": {"cvssMetricV31": [{"type": "Primary", "cvssData": {"baseScore": 6.5, "baseSeverity": "MEDIUM"}}]}}},
					{"cve": {"id": "CVE-2025-0006", "vulnStatus": "Analyzed", "metrics": {"cvssMetricV31": [{"type": "Primary", "cvssData": {"baseScore": 5.3, "baseSeverity": "MEDIUM"}}]}}}
				]
			}`))
			return
		}
		w.Write([]byte(`{"totalResults": 0, "vulnerabilities": []}`))
	}))
	defer nvd.Close()

	var redmineMu sync.Mutex
	var createdIssues []struct {
		Issue struct {
			Subject     string `json:"subject"`
			Description string `json:"description"`
		} `json:"issue"`
	}
	redmine := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == "GET" && strings.HasPrefix(r.URL.Path, "/issues.json"):
			w.Write([]byte(`{"issues": []}`))
		case r.Method == "POST" && r.URL.Path == "/issues.json":
			var payload struct {
				Issue struct {
					Subject     string `json:"subject"`
					Description string `json:"description"`
				} `json:"issue"`
			}
			_ = json.NewDecoder(r.Body).Decode(&payload)
			redmineMu.Lock()
			createdIssues = append(createdIssues, payload)
			redmineMu.Unlock()
			w.WriteHeader(http.StatusCreated)
			w.Write([]byte(`{"issue": {"id": 99999}}`))
		default:
			w.Write([]byte(`{}`))
		}
	}))
	defer redmine.Close()

	var webhookMu sync.Mutex
	var webhookBodies []string
	webhook := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		webhookMu.Lock()
		webhookBodies = append(webhookBodies, string(b))
		webhookMu.Unlock()
		w.Write([]byte(`{"result":"success"}`))
	}))
	defer webhook.Close()

	oldEOL, oldNVD := eolAPIBase, nvdAPIBase
	oldAlarm, oldRedmine := monocommon.Config.Alarm, monocommon.Config.Redmine
	oldIdent, oldCfg := monocommon.Config.Identifier, VersionCheckConfig.CVE

	eolAPIBase = eol.URL
	nvdAPIBase = nvd.URL
	monocommon.Config.Identifier = "monolab-test"
	monocommon.Config.Alarm.Enabled = true
	monocommon.Config.Alarm.Webhook_urls = []string{webhook.URL}
	monocommon.Config.Redmine.Enabled = true
	monocommon.Config.Redmine.Url = redmine.URL
	monocommon.Config.Redmine.Display_url = redmine.URL
	monocommon.Config.Redmine.Project_id = "monolab"
	monocommon.Config.Redmine.Api_key = "test-redmine-key"
	VersionCheckConfig.CVE.Disabled = false
	VersionCheckConfig.CVE.MaxItems = 5

	defer func() {
		eolAPIBase = oldEOL
		nvdAPIBase = oldNVD
		monocommon.Config.Alarm = oldAlarm
		monocommon.Config.Redmine = oldRedmine
		monocommon.Config.Identifier = oldIdent
		VersionCheckConfig.CVE = oldCfg
	}()

	CheckLatestVersions([]AppVersion{
		{Name: "Redis", OldVersion: "7.2.4"},
		{Name: "Docker Client", OldVersion: "28.0.1"},
	})

	redmineMu.Lock()
	if len(createdIssues) != 1 {
		redmineMu.Unlock()
		t.Fatalf("created %d Redmine issues, want 1 (only Redis has CVEs)", len(createdIssues))
	}
	issue := createdIssues[0].Issue
	redmineMu.Unlock()

	if !strings.Contains(issue.Subject, "Redis güvenlik güncellemesi gerekli") {
		t.Errorf("unexpected Redmine subject: %q", issue.Subject)
	}
	for i := 1; i <= 6; i++ {
		wantLink := fmt.Sprintf("[CVE-2025-000%d](https://nvd.nist.gov/vuln/detail/CVE-2025-000%d)", i, i)
		if !strings.Contains(issue.Description, wantLink) {
			t.Errorf("Redmine description missing all CVEs (%q):\n%s", wantLink, issue.Description)
		}
	}

	webhookMu.Lock()
	defer webhookMu.Unlock()
	if len(webhookBodies) != 2 {
		t.Fatalf("got %d webhook payloads, want 2: %v", len(webhookBodies), webhookBodies)
	}

	for _, body := range webhookBodies {
		if strings.Contains(body, "Redis") {
			if !strings.Contains(body, "(+1 more)") {
				t.Errorf("Redis alarm missing (+1 more) truncation:\n%s", body)
			}
			if !strings.Contains(body, "Redmine Issue: "+redmine.URL+"/issues/99999") {
				t.Errorf("Redis alarm missing Redmine Issue link:\n%s", body)
			}
		}
		if strings.Contains(body, "Docker Client") && strings.Contains(body, "Redmine Issue:") {
			t.Errorf("Docker alarm should not have a Redmine Issue link:\n%s", body)
		}
	}

	// Upgrading Redis to latest should invoke CheckUp cleanly without error.
	CheckLatestVersions([]AppVersion{
		{Name: "Redis", OldVersion: "7.2.17"},
	})
}
