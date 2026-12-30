//go:build linux

package common

import (
	"strings"
	"testing"

	"github.com/monobilisim/monokit/common/healthdb"
)

func TestCheckWindowsClient_AlarmsPerFixBuildAndClosesWhenPatched(t *testing.T) {
	env := newFlowEnv(t)
	resetFlowState(t, "windows_client_eol")
	env.eol["windows"] = `[
		{"cycle":"11-26h2-w","releaseLabel":"11 26H2 (W)","latest":"10.0.26300","eol":"2028-10-10"},
		{"cycle":"11-25h2-w","releaseLabel":"11 25H2 (W)","latest":"10.0.26200","eol":"2027-10-12"}
	]`
	windowsHost = windowsHostInfo{EditionID: "Professional", IIS: true, RDP: true}

	const crit = "cpe:2.3:o:microsoft:windows_11_25h2:*:*:*:*:*:*:x64:*"
	records := []string{
		nvdRecord("CVE-2026-1001", 9.8, "Windows HTTP.sys Remote Code Execution Vulnerability", crit, "10.0.26200.4000"),
		nvdRecord("CVE-2026-1002", 8.8, "Windows Remote Desktop Services Remote Code Execution Vulnerability", crit, "10.0.26200.4500"),
		`{"cve":{"id":"CVE-2013-3900","vulnStatus":"Analyzed","configurations":[{"nodes":[{"cpeMatch":[{"vulnerable":true,"criteria":"cpe:2.3:o:microsoft:windows_11_25h2:-:*:*:*:*:*:*:*"}]}]}]}}`,
	}
	env.nvdPages = func(cpe string) (int, []string) {
		if strings.Contains(cpe, ":10.0.26200.1000:") {
			return len(records), records
		}
		return 1, records[2:3]
	}

	run := func(build string) {
		CheckLatestVersions([]AppVersion{{Name: "Windows 11 25H2", OldVersion: build}})
	}

	run("10.0.26200.1000")
	alarms, created, closed, urls := env.snapshot()
	if len(urls) != 2 || !strings.Contains(urls[0], "windows_11_25h2%3A10.0.26200.1000") {
		t.Fatalf("unexpected NVD requests: %v", urls)
	}
	if len(alarms) != 1 {
		t.Fatalf("alarms %d, want 1: %v", len(alarms), alarms)
	}
	for _, want := range []string{
		"Update required: Windows 11 25H2 build 10.0.26200.1000",
		"2 known CVEs are fixed in later builds (all of them by 10.0.26200.4500)",
		"IIS / HTTP.sys: 1, Remote Desktop: 1",
		"/issues/4242",
	} {
		if !strings.Contains(alarms[0], want) {
			t.Errorf("alarm lacks %q:\n%s", want, alarms[0])
		}
	}
	if len(created) != 1 || !strings.Contains(created[0], "10.0.26200.1000 -> 10.0.26200.4500, 2 CVE") {
		t.Fatalf("issue not as expected: %v", created)
	}
	if closed != 0 {
		t.Fatalf("closed %d issues", closed)
	}

	run("10.0.26200.1000")
	if alarms, _, _, urls := env.snapshot(); len(alarms) != 1 || len(urls) != 2 {
		t.Fatalf("rechecked within a day: %d alarms, %d NVD requests", len(alarms), len(urls))
	}

	expireCheck(t, "windows_client_eol")
	run("10.0.26200.1000")
	if alarms, _, _, _ := env.snapshot(); len(alarms) != 1 {
		t.Fatalf("alarmed again for same fixing build: %v", alarms)
	}

	run("10.0.26200.4500")
	if alarms, created, closed, _ := env.snapshot(); len(alarms) != 1 || len(created) != 1 || closed != 1 {
		t.Fatalf("after patching: %d alarms, %d created, %d closed", len(alarms), len(created), closed)
	}
}

func TestCheckWindowsClient_EOLWithNoFixableCVEsOpensRedmineIssue(t *testing.T) {
	t.Run("with unfixed CVEs", func(t *testing.T) {
		env := newFlowEnv(t)
		resetFlowState(t, "windows_client_eol")
		env.eol["windows"] = `[
			{"cycle":"11-26h2-w","releaseLabel":"11 26H2 (W)","latest":"10.0.26300","eol":"2028-10-10"},
			{"cycle":"11-21h2-w","releaseLabel":"11 21H2 (W)","latest":"10.0.22000","eol":"2023-10-10"}
		]`
		windowsHost = windowsHostInfo{EditionID: "Professional", IIS: true}
		env.nvdPages = func(cpe string) (int, []string) {
			if strings.Contains(cpe, "windows_11_21h2") {
				return 1, []string{nvdRecord("CVE-2021-40462", 7.8, "Windows HTTP.sys EoP", "cpe:2.3:o:microsoft:windows_11_21h2:-:*:*:*:*:*:*:*", "")}
			}
			return 0, nil
		}

		CheckLatestVersions([]AppVersion{{Name: "Windows 11 21H2", OldVersion: "10.0.22000.3147"}})
		alarms, created, closed, _ := env.snapshot()
		if len(alarms) != 1 || !strings.Contains(alarms[0], "End of life: Windows 11 21H2 10.0.22000.3147") || !strings.Contains(alarms[0], "10.0.26300") {
			t.Fatalf("unexpected EOL alarm: %v", alarms)
		}
		if len(created) != 1 || !strings.Contains(created[0], "10.0.22000.3147 -> 10.0.26300, 1 CVE") || !strings.Contains(created[0], "**Destek Durumu:**") {
			t.Fatalf("unexpected EOL issue: %v", created)
		}
		if closed != 0 {
			t.Fatalf("closed %d issues", closed)
		}

		expireCheck(t, "windows_client_eol")
		CheckLatestVersions([]AppVersion{{Name: "Windows 11 21H2", OldVersion: "10.0.22000.3147"}})
		if alarms, created, closed, _ := env.snapshot(); len(alarms) != 1 || len(created) != 1 || closed != 0 {
			t.Fatalf("second run duplicated or closed: %d alarms, %d created, %d closed", len(alarms), len(created), closed)
		}

		CheckLatestVersions([]AppVersion{{Name: "Windows 11 26H2", OldVersion: "10.0.26300.1000"}})
		if _, _, closed, _ := env.snapshot(); closed != 1 {
			t.Fatalf("expected issue closed after upgrading to supported release, closed=%d", closed)
		}
	})

	t.Run("with zero CVEs", func(t *testing.T) {
		env := newFlowEnv(t)
		resetFlowState(t, "windows_client_eol")
		env.eol["windows"] = `[
			{"cycle":"11-26h2-w","releaseLabel":"11 26H2 (W)","latest":"10.0.26300","eol":"2028-10-10"},
			{"cycle":"11-21h2-w","releaseLabel":"11 21H2 (W)","latest":"10.0.22000","eol":"2023-10-10"}
		]`
		windowsHost = windowsHostInfo{EditionID: "Professional"}
		env.nvdPages = func(cpe string) (int, []string) { return 0, nil }

		CheckLatestVersions([]AppVersion{{Name: "Windows 11 21H2", OldVersion: "10.0.22000.3147"}})
		alarms, created, closed, _ := env.snapshot()
		if len(alarms) != 1 || !strings.Contains(alarms[0], "End of life: Windows 11 21H2 10.0.22000.3147") {
			t.Fatalf("unexpected EOL alarm: %v", alarms)
		}
		if len(created) != 1 || !strings.Contains(created[0], "desteği sona erdi (10.0.22000.3147 -> 10.0.26300)") {
			t.Fatalf("unexpected EOL issue: %v", created)
		}
		if closed != 0 {
			t.Fatalf("closed %d issues", closed)
		}
	})
}

func TestCheckWindowsClient_EOLPatchedWithinSameBranchKeepsIssueOpen(t *testing.T) {
	env := newFlowEnv(t)
	resetFlowState(t, "windows_client_eol")
	env.eol["windows"] = `[
		{"cycle":"11-26h2-w","releaseLabel":"11 26H2 (W)","latest":"10.0.26300","eol":"2028-10-10"},
		{"cycle":"11-21h2-w","releaseLabel":"11 21H2 (W)","latest":"10.0.22000","eol":"2023-10-10"}
	]`
	windowsHost = windowsHostInfo{EditionID: "Professional"}
	const crit = "cpe:2.3:o:microsoft:windows_11_21h2:*:*:*:*:*:*:x64:*"
	env.nvdPages = func(cpe string) (int, []string) {
		if strings.Contains(cpe, ":10.0.22000.194:") {
			return 1, []string{nvdRecord("CVE-2021-40449", 7.8, "Win32k EoP", crit, "10.0.22000.258")}
		}
		return 0, nil
	}

	CheckLatestVersions([]AppVersion{{Name: "Windows 11 21H2", OldVersion: "10.0.22000.194"}})
	if alarms, created, closed, _ := env.snapshot(); len(alarms) != 1 || len(created) != 1 || closed != 0 {
		t.Fatalf("initial EOL+fixable run: %d alarms, %d created, %d closed", len(alarms), len(created), closed)
	}

	CheckLatestVersions([]AppVersion{{Name: "Windows 11 21H2", OldVersion: "10.0.22000.3147"}})
	if alarms, created, closed, _ := env.snapshot(); len(alarms) != 1 || len(created) != 1 || closed != 0 {
		t.Fatalf("patched within EOL branch: %d alarms, %d created, %d closed", len(alarms), len(created), closed)
	}
}

func TestCheckWindowsClient_NVDFailureRetries(t *testing.T) {
	env := newFlowEnv(t)
	resetFlowState(t, "windows_client_eol")
	env.eol["windows"] = `[{"cycle":"11-25h2-w","releaseLabel":"11 25H2 (W)","latest":"10.0.26200","eol":"2027-10-12"}]`
	env.nvdFail = true

	CheckLatestVersions([]AppVersion{{Name: "Windows 11 25H2", OldVersion: "10.0.26200.1000"}})
	if alarms, created, _, _ := env.snapshot(); len(alarms) != 0 || len(created) != 0 {
		t.Fatalf("alarmed or opened issue despite NVD failure: alarms=%v created=%v", alarms, created)
	}
	if _, _, _, found, _ := healthdb.GetJSON("eol_alarm", "windows_client_eol"); found {
		t.Fatal("state saved although NVD failed")
	}
}

func TestCheckWindowsClient_EOLFetchFailureKeepsIssueOpen(t *testing.T) {
	env := newFlowEnv(t)
	resetFlowState(t, "windows_client_eol")
	env.eol["windows"] = `[
		{"cycle":"11-26h2-w","releaseLabel":"11 26H2 (W)","latest":"10.0.26300","eol":"2028-10-10"},
		{"cycle":"11-21h2-w","releaseLabel":"11 21H2 (W)","latest":"10.0.22000","eol":"2023-10-10"}
	]`
	windowsHost = windowsHostInfo{EditionID: "Professional"}
	env.nvdPages = func(cpe string) (int, []string) { return 0, nil }

	CheckLatestVersions([]AppVersion{{Name: "Windows 11 21H2", OldVersion: "10.0.22000.3147"}})
	if alarms, created, closed, _ := env.snapshot(); len(alarms) != 1 || len(created) != 1 || closed != 0 {
		t.Fatalf("initial EOL run: %d alarms, %d created, %d closed", len(alarms), len(created), closed)
	}

	expireCheck(t, "windows_client_eol")
	env.mu.Lock()
	delete(env.eol, "windows")
	env.mu.Unlock()
	CheckLatestVersions([]AppVersion{{Name: "Windows 11 21H2", OldVersion: "10.0.22000.3147"}})
	if _, _, closed, _ := env.snapshot(); closed != 0 {
		t.Fatalf("closed open EOL issue when endoflife.date failed: closed=%d", closed)
	}
}

func TestCheckWindowsClient_EOLFiltersCrossBranchLeaks(t *testing.T) {
	env := newFlowEnv(t)
	resetFlowState(t, "windows_client_eol")
	env.eol["windows"] = `[
		{"cycle":"11-26h2-w","releaseLabel":"11 26H2 (W)","latest":"10.0.26300","eol":"2028-10-10"},
		{"cycle":"11-21h2-w","releaseLabel":"11 21H2 (W)","latest":"10.0.22000","eol":"2023-10-10"}
	]`
	windowsHost = windowsHostInfo{EditionID: "Professional"}
	env.nvdPages = func(cpe string) (int, []string) {
		return 2, []string{
			nvdRecord("CVE-2023-28252", 7.8, "Win32k EoP", "cpe:2.3:o:microsoft:windows_11_21h2:*:*:*:*:*:*:x64:*", "10.0.22621.1555"),
			nvdRecord("CVE-2021-40462", 7.8, "Windows HTTP.sys EoP", "cpe:2.3:o:microsoft:windows_11_21h2:-:*:*:*:*:*:*:*", ""),
		}
	}

	CheckLatestVersions([]AppVersion{{Name: "Windows 11 21H2", OldVersion: "10.0.22000.3147"}})
	alarms, created, _, _ := env.snapshot()
	if len(created) != 1 || strings.Contains(created[0], "10.0.22621.1555") || !strings.Contains(created[0], "1 CVE") {
		t.Fatalf("cross-branch leak or total mismatch in issue: %v", created)
	}
	if len(alarms) != 1 || !strings.Contains(alarms[0], "CVEs (1 total") {
		t.Fatalf("unexpected alarm count: %v", alarms)
	}
}

func TestCheckWindowsClient_CVEDisabledClosesEOLOnUpgrade(t *testing.T) {
	env := newFlowEnv(t)
	resetFlowState(t, "windows_client_eol")
	VersionCheckConfig.CVE.Disabled = true
	env.eol["windows"] = `[
		{"cycle":"11-26h2-w","releaseLabel":"11 26H2 (W)","latest":"10.0.26300","eol":"2028-10-10"},
		{"cycle":"11-21h2-w","releaseLabel":"11 21H2 (W)","latest":"10.0.22000","eol":"2023-10-10"}
	]`
	windowsHost = windowsHostInfo{EditionID: "Professional"}

	CheckLatestVersions([]AppVersion{{Name: "Windows 11 21H2", OldVersion: "10.0.22000.3147"}})
	if alarms, created, closed, _ := env.snapshot(); len(alarms) != 1 || len(created) != 1 || closed != 0 {
		t.Fatalf("initial CVE-disabled EOL run: %d alarms, %d created, %d closed", len(alarms), len(created), closed)
	}

	CheckLatestVersions([]AppVersion{{Name: "Windows 11 26H2", OldVersion: "10.0.26300.1000"}})
	if _, _, closed, _ := env.snapshot(); closed != 1 {
		t.Fatalf("expected issue closed on upgrade with CVE disabled, closed=%d", closed)
	}
}
