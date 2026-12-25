package common

import (
	"strings"
	"testing"
	"time"
)

func TestParseSQLPlusVersion(t *testing.T) {
	tests := []struct{ name, out, want string }{
		// Captured from a Windows Oracle 12.1 home.
		{"12c", "\r\nSQL*Plus: Release 12.1.0.2.0 Production\r\n\r\n", "12.1.0.2.0"},
		{"19c", "\nSQL*Plus: Release 19.0.0.0.0 - Production\nVersion 19.24.0.0.0\n\n", "19.24.0.0.0"},
		{"garbage", "sqlplus: command not found", ""},
	}
	for _, tt := range tests {
		if got := parseSQLPlusVersion(tt.out); got != tt.want {
			t.Errorf("%s: got %q, want %q", tt.name, got, tt.want)
		}
	}
}

func TestNormalizeVersionForEOL_WindowsProducts(t *testing.T) {
	tests := []struct{ slug, in, want string }{
		{"oracle-database", "12.1.0.2.0", "12.1.0.2"},
		{"oracle-database", "11.2.0.4.0", "11.2.0.4"},
		{"oracle-database", "19.24.0.0.0", "19.24"},
		{"oracle-database", "21.24.0.0.0", "21.24"},
		{"oracle-database", "23.26.4.0.0", "23.26.4"},
		{"oracle-database", "19.33", "19.33"},
		{"mssqlserver", "16.0.4335.5 CU28+GDR", "16.0.4335.5"},
		{"mssqlserver", "13.0.6500.1 GDR", "13.0.6500.1"},
		{"mssqlserver", "17.0.1000.7", "17.0.1000.7"},
		{"eclipse-temurin", "1.8.0_402", "8.0.402"},
		{"nginx", "1.26.3", "1.26.3"},
	}
	for _, tt := range tests {
		if got := normalizeVersionForEOL(tt.slug, tt.in); got != tt.want {
			t.Errorf("normalizeVersionForEOL(%q, %q) = %q, want %q", tt.slug, tt.in, got, tt.want)
		}
	}
}

// sqlServerCycles is a slice of the real endoflife.date mssqlserver data.
var sqlServerCycles = []EOLCycle{
	{Cycle: "17.0", ReleaseLabel: "2025", Latest: "17.0.5075.4 CU11+GDR", LatestGdr: "17.0.1165.4", EOL: "2036-01-06"},
	{Cycle: "16.0", ReleaseLabel: "2022 '__CODENAME__'", Latest: "16.0.4335.5 CU28+GDR", LatestGdr: "16.0.1230.4", EOL: "2033-01-11"},
	{Cycle: "13.0-sp3-acp", Latest: "13.0.7095.1 Azure Connect pack+GDR", LatestGdr: "13.0.7095.1", EOL: "2026-07-14", ExtendedSupport: "2029-07-17"},
	{Cycle: "13.0-sp3", ReleaseLabel: "2016 SP3", Latest: "13.0.6500.1 GDR", LatestGdr: "13.0.6500.1", EOL: "2026-07-14", ExtendedSupport: "2029-07-17"},
	{Cycle: "13.0-sp2", Latest: "13.0.5893.48 CU17+GDR", LatestGdr: "13.0.5108.50", EOL: "2022-10-11", ExtendedSupport: false},
	{Cycle: "10.50-sp3", Latest: "10.50.6785.2 GDR", LatestGdr: "10.50.6785.2", EOL: "2019-07-09"},
	{Cycle: "10.0-sp4", Latest: "10.0.6814.4 CU17+GDR", LatestGdr: "10.0.6814.4", EOL: "2019-07-09"},
	{Cycle: "13.0", Latest: "13.0.2218.0 CU9+GDR", LatestGdr: "13.0.1745.2", EOL: "2018-01-09"},
}

func TestMatchSQLServerCycle(t *testing.T) {
	tests := []struct{ build, want string }{
		{"17.0.1000.7", "17.0"},
		{"17.0.9999.1", "17.0"}, // newer than endoflife.date knows
		{"16.0.4135.4", "16.0"},
		{"13.0.6300.2", "13.0-sp3"},
		{"13.0.6500.1", "13.0-sp3"},
		{"13.0.7050.2", "13.0-sp3-acp"},
		{"13.0.5893.48", "13.0-sp2"},
		{"13.0.1601.5", "13.0"},
		{"10.50.6000.34", "10.50-sp3"},
		{"10.0.6000.29", "10.0-sp4"},
	}
	for _, tt := range tests {
		c := matchEOLCycle("mssqlserver", sqlServerCycles, tt.build)
		if c == nil {
			t.Errorf("%s: no cycle, want %s", tt.build, tt.want)
			continue
		}
		if c.Cycle != tt.want {
			t.Errorf("%s: cycle %s, want %s", tt.build, c.Cycle, tt.want)
		}
	}
	if c := matchEOLCycle("mssqlserver", sqlServerCycles, "15.0.4000.1"); c != nil {
		t.Errorf("15.0 is not in the data, got cycle %s", c.Cycle)
	}
}

func TestSQLServerTargetBuild(t *testing.T) {
	c := &sqlServerCycles[0]
	tests := []struct{ build, want string }{
		{"17.0.1000.7", "17.0.1165.4"},          // RTM: the GDR track
		{"17.0.1165.4", "17.0.1165.4"},          // up to date on GDR
		{"17.0.4005.7", "17.0.5075.4 CU11+GDR"}, // CU track
		{"17.0.5075.4", "17.0.5075.4 CU11+GDR"},
	}
	for _, tt := range tests {
		if got := cycleLatest("mssqlserver", c, tt.build); got != tt.want {
			t.Errorf("%s: target %q, want %q", tt.build, got, tt.want)
		}
	}
	if got := cycleLatest("nginx", &EOLCycle{Latest: "1.26.3", LatestGdr: "x"}, "1.26.1"); got != "1.26.3" {
		t.Errorf("other products use latest, got %q", got)
	}
}

func TestSQLServerCPEProduct(t *testing.T) {
	for build, want := range map[string]string{"17.0.1000.7": "sql_server_2025", "16.0.4135.4": "sql_server_2022", "13.0.6300.2": "sql_server_2016"} {
		if got, ok := sqlServerCPEProduct(build); !ok || got != want {
			t.Errorf("%s: got %q %v, want %q", build, got, ok, want)
		}
	}
	if _, ok := sqlServerCPEProduct("9.0.5324.0"); ok {
		t.Error("SQL Server 2005 has no mapping")
	}
}

func TestEOLLookup_WindowsApps(t *testing.T) {
	tests := []struct{ name, slug, key string }{
		{"SQL Server (SQLEXPRESS)", "mssqlserver", "mssql_sqlexpress_eol"},
		{"SQL Server (MSSQLSERVER)", "mssqlserver", "mssql_mssqlserver_eol"},
		{"Oracle Database (OraDB12Home1)", "oracle-database", "oracle_oradb12home1_eol"},
	}
	for _, tt := range tests {
		slug, key, ok := eolLookup(tt.name)
		if !ok || slug != tt.slug || key != tt.key {
			t.Errorf("eolLookup(%q) = %q, %q, %v; want %q, %q", tt.name, slug, key, ok, tt.slug, tt.key)
		}
	}
	if _, ok := windowsServerReleaseByName("Windows Server 2025"); !ok {
		t.Error("Windows Server 2025 not found by name")
	}
}

func TestNVDFixedVersion(t *testing.T) {
	configs := []nvdConfiguration{{Nodes: []struct {
		CPEMatch []nvdCPEMatch `json:"cpeMatch"`
	}{{CPEMatch: []nvdCPEMatch{
		// GDR and CU ranges, as NVD lists them for SQL Server.
		{Vulnerable: true, Criteria: "cpe:2.3:a:microsoft:sql_server_2022:*:*:*:*:*:*:x64:*", VersionStartIncluding: "16.0.1000.6", VersionEndExcluding: "16.0.1135.2"},
		{Vulnerable: true, Criteria: "cpe:2.3:a:microsoft:sql_server_2022:*:*:*:*:*:*:x64:*", VersionStartIncluding: "16.0.4003.1", VersionEndExcluding: "16.0.4140.3"},
		// Another product and a non-vulnerable platform entry are ignored.
		{Vulnerable: true, Criteria: "cpe:2.3:a:microsoft:sql_server_2019:*:*:*:*:*:*:x64:*", VersionEndExcluding: "99.0"},
		{Vulnerable: false, Criteria: "cpe:2.3:a:microsoft:sql_server_2022:*:*:*:*:*:*:x64:*", VersionEndExcluding: "16.0.1.0"},
	}}}}}
	tests := []struct{ version, want string }{
		{"16.0.1000.6", "16.0.1135.2"},
		{"16.0.4100.1", "16.0.4140.3"},
		{"16.0.4140.3", ""}, // already fixed
		{"16.0.2000.1", ""}, // between the ranges
	}
	for _, tt := range tests {
		if got := nvdFixedVersion(configs, "microsoft:sql_server_2022", tt.version); got != tt.want {
			t.Errorf("%s: fixed in %q, want %q", tt.version, got, tt.want)
		}
	}
}

func TestWindowsFixableCVEs(t *testing.T) {
	items := []CVEItem{
		{ID: "CVE-1", FixedVersion: "10.0.26100.4061"},
		{ID: "CVE-2", FixedVersion: "10.0.26100.33730"},
		{ID: "CVE-2013-3900"}, // no fixing build
		{ID: "CVE-3", FixedVersion: "10.0.26100.9999"},
	}
	fixable, target := windowsFixableCVEs(items)
	if len(fixable) != 3 || target != "10.0.26100.33730" {
		t.Fatalf("got %d fixable, target %s", len(fixable), target)
	}
	if fixable, target := windowsFixableCVEs([]CVEItem{{ID: "CVE-2013-3900"}}); len(fixable) != 0 || target != "" {
		t.Fatalf("got %d fixable, target %q", len(fixable), target)
	}
}

func TestWindowsRoleNotes(t *testing.T) {
	old := windowsHost
	defer func() { windowsHost = old }()
	items := []CVEItem{
		{ID: "CVE-1", Summary: "Windows HTTP.sys Remote Code Execution Vulnerability"},
		{ID: "CVE-2", Summary: "Internet Information Services (IIS) Denial of Service Vulnerability"},
		{ID: "CVE-3", Summary: "Windows Remote Desktop Services Remote Code Execution Vulnerability"},
		{ID: "CVE-4", Summary: "Windows Kernel Elevation of Privilege Vulnerability"},
	}
	windowsHost = windowsHostInfo{IIS: true, RDP: true}
	got := strings.Join(windowsRoleNotes(items), ", ")
	if got != "IIS / HTTP.sys: 2, Remote Desktop: 1" {
		t.Fatalf("got %q", got)
	}
	windowsHost = windowsHostInfo{}
	if notes := windowsRoleNotes(items); len(notes) != 0 {
		t.Fatalf("roles not on this host: %v", notes)
	}
}

func TestCycleEOLNote(t *testing.T) {
	now := time.Date(2026, 12, 25, 0, 0, 0, 0, time.UTC)
	tests := []struct {
		name  string
		cycle EOLCycle
		want  string
	}{
		{"oracle 12.1", EOLCycle{Cycle: "12.1", ReleaseLabel: "12c Release 1", EOL: "2018-07-31", ExtendedSupport: "2022-07-31"},
			"12c Release 1 reached end of support on 2018-07-31 (extended support ended 2022-07-31)"},
		{"sql 2016 sp3", sqlServerCycles[3], "2016 SP3 reached end of support on 2026-07-14 (paid extended support until 2029-07-17)"},
		{"codename placeholder", EOLCycle{Cycle: "14.0", ReleaseLabel: "2017 '__CODENAME__'", EOL: "2026-01-01"}, "2017 reached end of support on 2026-01-01"},
		{"boolean", EOLCycle{Cycle: "x", EOL: true}, "x reached end of support"},
		{"supported", sqlServerCycles[0], ""},
		{"no date", EOLCycle{Cycle: "y", EOL: false}, ""},
	}
	for _, tt := range tests {
		if got := cycleEOLNote(&tt.cycle, now); got != tt.want {
			t.Errorf("%s: got %q, want %q", tt.name, got, tt.want)
		}
	}
	if got := newestSupportedLatest(sqlServerCycles, now); got != "17.0.5075.4 CU11+GDR" {
		t.Errorf("newest supported: %q", got)
	}
}
