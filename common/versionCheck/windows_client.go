package common

import (
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"runtime"
	"strings"
	"time"

	monocommon "github.com/monobilisim/monokit/common"
	"github.com/monobilisim/monokit/common/healthdb"
	issues "github.com/monobilisim/monokit/common/redmine/issues"
	"github.com/rs/zerolog/log"
)

type windowsClientRelease struct {
	Name      string
	CPE       string
	EOLPrefix string
}

var windowsClientReleases = map[int]windowsClientRelease{
	10240: {"Windows 10 1507", "windows_10_1507", "10-1507"},
	10586: {"Windows 10 1511", "windows_10_1511", "10-1511"},
	14393: {"Windows 10 1607", "windows_10_1607", "10-1607"},
	15063: {"Windows 10 1703", "windows_10_1703", "10-1703"},
	16299: {"Windows 10 1709", "windows_10_1709", "10-1709"},
	17134: {"Windows 10 1803", "windows_10_1803", "10-1803"},
	17763: {"Windows 10 1809", "windows_10_1809", "10-1809"},
	18362: {"Windows 10 1903", "windows_10_1903", "10-1903"},
	18363: {"Windows 10 1909", "windows_10_1909", "10-1909"},
	19041: {"Windows 10 2004", "windows_10_2004", "10-2004"},
	19042: {"Windows 10 20H2", "windows_10_20h2", "10-20h2"},
	19043: {"Windows 10 21H1", "windows_10_21h1", "10-21h1"},
	19044: {"Windows 10 21H2", "windows_10_21h2", "10-21h2"},
	19045: {"Windows 10 22H2", "windows_10_22h2", "10-22h2"},
	22000: {"Windows 11 21H2", "windows_11_21h2", "11-21h2"},
	22621: {"Windows 11 22H2", "windows_11_22h2", "11-22h2"},
	22631: {"Windows 11 23H2", "windows_11_23h2", "11-23h2"},
	26100: {"Windows 11 24H2", "windows_11_24h2", "11-24h2"},
	26200: {"Windows 11 25H2", "windows_11_25h2", "11-25h2"},
	28000: {"Windows 11 26H1", "windows_11_26h1", "11-26h1"},
	26300: {"Windows 11 26H2", "windows_11_26h2", "11-26h2"},
}

func windowsClientReleaseByName(name string) (windowsClientRelease, bool) {
	for _, rel := range windowsClientReleases {
		if rel.Name == name {
			return rel, true
		}
	}
	return windowsClientRelease{}, false
}

const windowsClientStoreKey = "windows_client"

// WindowsClientCheck records Client Windows builds using CurrentBuildNumber because Windows 11 keeps "Windows 10" in ProductName.
func WindowsClientCheck() {
	if runtime.GOOS != "windows" {
		return
	}
	info, err := windowsOSInfo()
	if err != nil {
		log.Error().Err(err).Msg("Failed to read the Windows version")
		addToVersionErrors(fmt.Errorf("Windows Client: %w", err))
		return
	}
	if !strings.EqualFold(strings.TrimSpace(info.InstallationType), "Client") {
		if strings.TrimSpace(info.InstallationType) == "" {
			log.Warn().Str("product", info.ProductName).Int("build", info.Build).Msg("Windows InstallationType is empty; skipping client update check")
		}
		return
	}
	rel, ok := windowsClientReleases[info.Build]
	if !ok {
		log.Warn().Str("product", info.ProductName).Int("build", info.Build).Msg("Unknown Windows client build; skipping its update check")
		return
	}
	if strings.TrimSpace(info.EditionID) == "" {
		log.Warn().Str("product", info.ProductName).Int("build", info.Build).Msg("Windows EditionID is empty; defaulting to workstation EOL track")
	}
	windowsHost = info
	recordVersion(rel.Name, windowsClientStoreKey, info.version())
}

func windowsClientEditionTrack(editionID string) string {
	ed := strings.ToLower(strings.TrimSpace(editionID))
	isLTS := strings.Contains(ed, "enterprises") || strings.Contains(ed, "lts")
	switch {
	case strings.Contains(ed, "iot") && isLTS:
		return "iot-lts"
	case isLTS:
		return "e-lts"
	case strings.Contains(ed, "enterprise") || strings.HasPrefix(ed, "education"):
		return "e"
	default:
		return "w"
	}
}

func windowsClientEditionSuffixes(editionID string) []string {
	switch windowsClientEditionTrack(editionID) {
	case "iot-lts":
		return []string{"-iot-lts", "-iot", "-e-lts", "-e", ""}
	case "e-lts":
		return []string{"-e-lts", "-e", ""}
	case "e":
		return []string{"-e", ""}
	default:
		return []string{"-w", ""}
	}
}

func matchWindowsClientCycle(cycles []EOLCycle, prefix, editionID string) *EOLCycle {
	for _, suffix := range windowsClientEditionSuffixes(editionID) {
		want := prefix + suffix
		for i := range cycles {
			if cycles[i].Cycle == want {
				return &cycles[i]
			}
		}
	}
	return nil
}

func newestSupportedWindowsClient(cycles []EOLCycle, editionID string, now time.Time) string {
	track := windowsClientEditionTrack(editionID)
	var match func(cycle string) bool
	switch track {
	case "iot-lts":
		match = func(c string) bool { return strings.HasSuffix(c, "-iot-lts") }
	case "e-lts":
		match = func(c string) bool { return strings.HasSuffix(c, "-e-lts") }
	case "e":
		match = func(c string) bool { return strings.HasSuffix(c, "-e") && !strings.HasSuffix(c, "-e-lts") }
	default:
		match = func(c string) bool { return strings.HasSuffix(c, "-w") }
	}
	for i := range cycles {
		if _, ended := eolDate(cycles[i].EOL, now); !ended && match(cycles[i].Cycle) {
			return cycles[i].Latest
		}
	}
	return newestSupportedLatest(cycles, now)
}

func checkWindowsClient(client *http.Client, app AppVersion, rel windowsClientRelease) {
	current := cmp.Or(app.NewVersion, app.OldVersion)
	if current == "" {
		return
	}
	key := windowsClientStoreKey + "_eol"
	issueService := "cve_" + key

	unlock, err := healthdb.Lock("eol_alarm", key, eolLockTimeout)
	if err != nil {
		if errors.Is(err, healthdb.ErrLockTimeout) {
			log.Warn().Str("app", app.Name).Msg("Another monokit process is still checking Windows updates; skipping this run")
			return
		}
		log.Error().Err(err).Str("app", app.Name).Msg("Failed to take EOL alarm lock; continuing without it")
		unlock = func() {}
	}
	defer unlock()

	jsonStr, _, _, found, err := healthdb.GetJSON("eol_alarm", key)
	if err != nil {
		log.Error().Err(err).Str("app", app.Name).Msg("Failed to read EOL alarm state; skipping this run")
		return
	}
	var state windowsUpdateState
	if found && jsonStr != "" {
		json.Unmarshal([]byte(jsonStr), &state)
	}
	if state.AppVersion == current && time.Since(state.LastCheckTime) < 24*time.Hour {
		return
	}

	var eolNote, eolCycleID, eolTarget string
	eolKnown := false
	if cycles, err := fetchEOLCycles(client, "windows"); err == nil {
		if matched := matchWindowsClientCycle(cycles, rel.EOLPrefix, windowsHost.EditionID); matched != nil {
			eolKnown = true
			if note := cycleEOLNote(matched, time.Now()); note != "" {
				eolNote = note
				eolCycleID = matched.Cycle
				eolTarget = newestSupportedWindowsClient(cycles, windowsHost.EditionID, time.Now())
			}
		}
	} else {
		log.Warn().Err(err).Str("app", app.Name).Msg("Failed to fetch Windows EOL cycles from endoflife.date")
	}

	if !VersionCheckConfig.CVE.Disabled {
		res := fetchNVDAll(client, "o", "microsoft:"+rel.CPE, current)
		if res.Incomplete {
			log.Warn().Str("app", app.Name).Str("build", current).Msg("Could not get the full CVE list for this Windows build; retrying next run")
			return
		}
		fixable, target := windowsClientFixableCVEs(res.Items, current)

		switch {
		case len(fixable) > 0:
			if target != state.NotifiedBuild {
				sendWindowsClientUpdateAlarm(app.Name, current, target, fixable, eolNote, eolTarget, issueService)
				state.NotifiedBuild = target
				if eolNote != "" {
					state.NotifiedEOL = eolCycleID
				}
			}
		case eolNote != "":
			state.NotifiedBuild = ""
			if state.NotifiedEOL != eolCycleID {
				sendWindowsClientEOLAlarm(app.Name, current, eolTarget, eolNote, windowsClientEOLCVEs(res.Items, current), issueService)
				state.NotifiedEOL = eolCycleID
			}
		case !eolKnown && state.NotifiedEOL != "":
			log.Warn().Str("app", app.Name).Str("build", current).Msg("Windows EOL status unknown; keeping existing EOL issue open and retrying next run")
			return
		default:
			issues.CheckUp(issueService, fmt.Sprintf("%s için %s %s sürümünde güncellemeyle kapanan bilinen CVE kalmadı, kapatılıyor.", monocommon.Config.Identifier, app.Name, current))
			state.NotifiedBuild = ""
			if eolKnown {
				state.NotifiedEOL = ""
			}
		}
	} else {
		switch {
		case eolNote != "":
			if state.NotifiedEOL != eolCycleID {
				sendWindowsClientEOLAlarm(app.Name, current, eolTarget, eolNote, CVEResult{}, issueService)
				state.NotifiedEOL = eolCycleID
			}
		case eolKnown && state.NotifiedEOL != "":
			issues.CheckUp(issueService, fmt.Sprintf("%s için %s %s desteklenen bir sürüme yükseltildi, kapatılıyor.", monocommon.Config.Identifier, app.Name, current))
			state.NotifiedEOL = ""
		case !eolKnown && state.NotifiedEOL != "":
			log.Warn().Str("app", app.Name).Str("build", current).Msg("Windows EOL status unknown; keeping existing EOL issue open and retrying next run")
			return
		}
	}

	state.AppVersion = current
	state.LastCheckTime = time.Now()
	b, _ := json.Marshal(state)
	if err := healthdb.PutJSON("eol_alarm", key, string(b), nil, time.Now()); err != nil {
		log.Error().Err(err).Str("app", app.Name).Msg("Failed to save EOL alarm state")
	}
}

func windowsBuildPrefix(version string) string {
	parts := strings.Split(version, ".")
	if len(parts) < 3 {
		return ""
	}
	return strings.Join(parts[:3], ".") + "."
}

// windowsClientFixableCVEs drops cross-branch NVD versionEndExcluding entries (e.g. 22H2 builds on a 21H2 record).
func windowsClientFixableCVEs(items []CVEItem, current string) ([]CVEItem, string) {
	prefix := windowsBuildPrefix(current)
	var fixable []CVEItem
	target := ""
	for _, item := range items {
		if item.FixedVersion == "" {
			continue
		}
		if prefix != "" && !strings.HasPrefix(item.FixedVersion, prefix) {
			continue
		}
		fixable = append(fixable, item)
		if target == "" || compareVersions(item.FixedVersion, target) > 0 {
			target = item.FixedVersion
		}
	}
	return fixable, target
}

// windowsClientEOLCVEs keeps unfixed CVEs and same-branch entries so cross-branch NVD leaks do not appear in EOL issues.
func windowsClientEOLCVEs(items []CVEItem, current string) CVEResult {
	prefix := windowsBuildPrefix(current)
	var filtered []CVEItem
	for _, item := range items {
		if item.FixedVersion != "" && prefix != "" && !strings.HasPrefix(item.FixedVersion, prefix) {
			continue
		}
		filtered = append(filtered, item)
	}
	return CVEResult{Items: filtered, Total: len(filtered)}
}

func sendWindowsClientUpdateAlarm(appName, current, target string, fixable []CVEItem, eolNote, eolTarget, issueService string) {
	identifier := monocommon.Config.Identifier
	res := CVEResult{Items: fixable, Total: len(fixable)}
	roleNotes := windowsRoleNotes(fixable)

	msg := fmt.Sprintf("[versionCheck - %s] [:warning:] Update required: %s build %s is missing cumulative updates; %d known CVEs are fixed in later builds (all of them by %s)",
		identifier, appName, current, len(fixable), target)
	if len(roleNotes) > 0 {
		msg += "\nAffecting roles on this host: " + strings.Join(roleNotes, ", ")
	}
	if eolNote != "" {
		msg += "\nEnd of life: " + eolNote
		if eolTarget != "" {
			msg += fmt.Sprintf("; the newest supported release is %s", eolTarget)
		}
	}
	if section := formatCVEAlarmSection(res, VersionCheckConfig.CVE.MaxItems); section != "" {
		msg += "\n" + section
	}

	subject := formatCVERedmineSubject(identifier, appName, current, target, len(fixable))
	description := formatCVERedmineDescription(identifier, appName, current, target, res)
	description += "\n\n**Çözüm:** Windows Update ile en son toplu güncellemeyi (cumulative update) kurun; build " + target + " ve sonrası bu CVE'lerin hepsini kapatır."
	if eolNote != "" {
		description += "\n**Destek Durumu:** " + eolNote
		if eolTarget != "" {
			description += " (Desteklenen güncel sürüm: " + eolTarget + ", bu dala yükselmek için yerinde sürüm yükseltmesi gerekir.)"
		}
	}
	if len(roleNotes) > 0 {
		description += "\n**Bu sunucudaki rollerle ilgili:** " + strings.Join(roleNotes, ", ")
	}
	issues.CheckDown(issueService, subject, description, true, 0)
	if id := issues.Show(issueService); id != "" {
		msg += "\n\nRedmine Issue: " + monocommon.GetRedmineDisplayUrl() + "/issues/" + id
	}

	log.Info().Str("app", appName).Str("build", current).Str("target", target).Int("cves", len(fixable)).Msg("Windows client cumulative updates missing, sending alarm")
	monocommon.Alarm(msg, "", "", false)
}

func sendWindowsClientEOLAlarm(appName, current, eolTarget, eolNote string, res CVEResult, issueService string) {
	identifier := monocommon.Config.Identifier
	roleNotes := windowsRoleNotes(res.Items)

	msg := fmt.Sprintf("[versionCheck - %s] [:warning:] End of life: %s %s: %s", identifier, appName, current, eolNote)
	if eolTarget != "" {
		msg += fmt.Sprintf("; the newest supported release is %s", eolTarget)
	}
	if len(roleNotes) > 0 {
		msg += "\nAffecting roles on this host: " + strings.Join(roleNotes, ", ")
	}
	if section := formatCVEAlarmSection(res, VersionCheckConfig.CVE.MaxItems); section != "" {
		msg += "\n" + section
	}

	var subject, description string
	if len(res.Items) > 0 {
		targetLabel := cmp.Or(eolTarget, "desteklenen sürüm")
		subject = formatCVERedmineSubject(identifier, appName, current, targetLabel, len(res.Items))
		description = formatCVERedmineDescription(identifier, appName, current, targetLabel, res)
		description += "\n\n**Destek Durumu:** " + eolNote
		if eolTarget != "" {
			description += "\n**Çözüm:** Bu dalın desteği sona erdiği için desteklenen güncel sürüme (" + eolTarget + ") yerinde yükseltme yapın."
		} else {
			description += "\n**Çözüm:** Bu dalın desteği sona erdiği için desteklenen güncel bir Windows sürümüne yükseltin."
		}
		if len(roleNotes) > 0 {
			description += "\n**Bu sunucudaki rollerle ilgili:** " + strings.Join(roleNotes, ", ")
		}
	} else {
		if eolTarget != "" {
			subject = fmt.Sprintf("%s için %s desteği sona erdi (%s -> %s)", identifier, appName, current, eolTarget)
		} else {
			subject = fmt.Sprintf("%s için %s desteği sona erdi (%s)", identifier, appName, current)
		}
		var sb strings.Builder
		fmt.Fprintf(&sb, "**Sunucu:** %s\n", identifier)
		fmt.Fprintf(&sb, "**Uygulama:** %s\n", appName)
		fmt.Fprintf(&sb, "**Mevcut Sürüm:** %s\n", current)
		if eolTarget != "" {
			fmt.Fprintf(&sb, "**Hedef Sürüm:** %s\n", eolTarget)
		}
		fmt.Fprintf(&sb, "**Destek Durumu:** %s\n", eolNote)
		if eolTarget != "" {
			fmt.Fprintf(&sb, "\n**Çözüm:** Bu dalın desteği sona erdiği için desteklenen güncel sürüme (%s) yerinde yükseltme yapın.", eolTarget)
		} else {
			sb.WriteString("\n**Çözüm:** Bu dalın desteği sona erdiği için desteklenen güncel bir Windows sürümüne yükseltin.")
		}
		description = sb.String()
	}

	issues.CheckDown(issueService, subject, description, true, 0)
	if id := issues.Show(issueService); id != "" {
		msg += "\n\nRedmine Issue: " + monocommon.GetRedmineDisplayUrl() + "/issues/" + id
	}

	log.Info().Str("app", appName).Str("build", current).Str("eol_target", eolTarget).Int("cves", len(res.Items)).Msg("Windows client release is end of life, sending alarm")
	monocommon.Alarm(msg, "", "", false)
}
