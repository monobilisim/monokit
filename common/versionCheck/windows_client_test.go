package common

import (
	"testing"
	"time"
)

var windowsClientCyclesSample = []EOLCycle{
	{Cycle: "11-26h2-e", ReleaseLabel: "11 26H2 (E)", Latest: "10.0.26300", EOL: "2029-10-09"},
	{Cycle: "11-26h2-w", ReleaseLabel: "11 26H2 (W)", Latest: "10.0.26300", EOL: "2028-10-10"},
	{Cycle: "11-25h2-e", ReleaseLabel: "11 25H2 (E)", Latest: "10.0.26200", EOL: "2028-10-10"},
	{Cycle: "11-25h2-w", ReleaseLabel: "11 25H2 (W)", Latest: "10.0.26200", EOL: "2027-10-12"},
	{Cycle: "11-24h2-iot-lts", ReleaseLabel: "11 24H2 IoT", Latest: "10.0.26100", EOL: "2034-10-10", LTS: true},
	{Cycle: "11-24h2-e-lts", ReleaseLabel: "11 24H2 (E)", Latest: "10.0.26100", EOL: "2029-10-09", LTS: true},
	{Cycle: "10-22h2", ReleaseLabel: "10 22H2", Latest: "10.0.19045", EOL: "2025-10-14", ExtendedSupport: "2028-10-10"},
	{Cycle: "11-21h2-e", ReleaseLabel: "11 21H2 (E)", Latest: "10.0.22000", EOL: "2024-10-08"},
	{Cycle: "11-21h2-w", ReleaseLabel: "11 21H2 (W)", Latest: "10.0.22000", EOL: "2023-10-10"},
}

func TestMatchWindowsClientCycle(t *testing.T) {
	tests := []struct {
		name      string
		prefix    string
		editionID string
		want      string
	}{
		{"win11 pro", "11-21h2", "Professional", "11-21h2-w"},
		{"win11 home empty", "11-21h2", "", "11-21h2-w"},
		{"win11 enterprise", "11-21h2", "Enterprise", "11-21h2-e"},
		{"win11 education", "11-21h2", "Education", "11-21h2-e"},
		{"win11 ltsc", "11-24h2", "EnterpriseS", "11-24h2-e-lts"},
		{"win11 ltsc eval", "11-24h2", "EnterpriseSEval", "11-24h2-e-lts"},
		{"win11 iot ltsc", "11-24h2", "IoTEnterpriseS", "11-24h2-iot-lts"},
		{"win11 iot ltsc eval", "11-24h2", "IoTEnterpriseSEval", "11-24h2-iot-lts"},
		{"win11 iot enterprise", "11-26h2", "IoTEnterprise", "11-26h2-e"},
		{"win10 22h2 single cycle", "10-22h2", "Professional", "10-22h2"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			c := matchWindowsClientCycle(windowsClientCyclesSample, tt.prefix, tt.editionID)
			if c == nil {
				t.Fatalf("no cycle matched for %s/%s, want %s", tt.prefix, tt.editionID, tt.want)
			}
			if c.Cycle != tt.want {
				t.Fatalf("got %s, want %s", c.Cycle, tt.want)
			}
		})
	}
}

func TestNewestSupportedWindowsClient(t *testing.T) {
	now := time.Date(2026, 12, 30, 0, 0, 0, 0, time.UTC)
	cycles := []EOLCycle{
		{Cycle: "11-26h2-e", Latest: "10.0.26300", EOL: "2029-10-09"},
		{Cycle: "11-25h2-w", Latest: "10.0.26200", EOL: "2027-10-12"},
		{Cycle: "11-24h2-iot-lts", Latest: "10.0.26100", EOL: "2034-10-10", LTS: true},
		{Cycle: "11-24h2-e-lts", Latest: "10.0.26100", EOL: "2029-10-09", LTS: true},
	}
	tests := []struct {
		editionID string
		want      string
	}{
		{"Professional", "10.0.26200"},
		{"Enterprise", "10.0.26300"},
		{"EnterpriseS", "10.0.26100"},
		{"IoTEnterpriseS", "10.0.26100"},
	}
	for _, tt := range tests {
		if got := newestSupportedWindowsClient(cycles, tt.editionID, now); got != tt.want {
			t.Errorf("%s: got %q, want %q", tt.editionID, got, tt.want)
		}
	}
}

func TestWindowsClientAndServerBuildSeparation(t *testing.T) {
	serverRel, ok := windowsServerReleases[26100]
	if !ok || serverRel.Name != "Windows Server 2025" {
		t.Fatalf("server 26100 changed: %+v ok=%v", serverRel, ok)
	}
	clientRel, ok := windowsClientReleases[26100]
	if !ok || clientRel.Name != "Windows 11 24H2" {
		t.Fatalf("client 26100 mismatch: %+v ok=%v", clientRel, ok)
	}
	for _, rel := range windowsClientReleases {
		if _, overlap := windowsServerReleaseByName(rel.Name); overlap {
			t.Errorf("client release name %q overlaps with server releases", rel.Name)
		}
	}
	for _, rel := range windowsServerReleases {
		if _, overlap := windowsClientReleaseByName(rel.Name); overlap {
			t.Errorf("server release name %q overlaps with client releases", rel.Name)
		}
	}
}

func TestWindowsClientFixableCVEs_DropsCrossBranchFixes(t *testing.T) {
	items := []CVEItem{
		{ID: "CVE-2024-38140", FixedVersion: "10.0.22000.3147"},
		{ID: "CVE-2024-43599", FixedVersion: "10.0.22000.3260"},
		{ID: "CVE-2023-28252", FixedVersion: "10.0.22621.1555"},
		{ID: "CVE-2013-3900"},
	}
	fixable, target := windowsClientFixableCVEs(items, "10.0.22000.2538")
	if len(fixable) != 2 || target != "10.0.22000.3260" {
		t.Fatalf("got %d fixable, target %q; want 2 and 10.0.22000.3260", len(fixable), target)
	}
}

func TestWindowsClientEOLCVEs_DropsCrossBranchFixesKeepsUnfixed(t *testing.T) {
	items := []CVEItem{
		{ID: "CVE-2023-28252", FixedVersion: "10.0.22621.1555"},
		{ID: "CVE-2021-40462"},
	}
	res := windowsClientEOLCVEs(items, "10.0.22000.3147")
	if res.Total != 1 || len(res.Items) != 1 || res.Items[0].ID != "CVE-2021-40462" {
		t.Fatalf("got total=%d items=%+v; want 1 unfixed CVE", res.Total, res.Items)
	}
}
