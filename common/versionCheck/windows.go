package common

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"regexp"
	"runtime"
	"strings"
	"time"

	monocommon "github.com/monobilisim/monokit/common"
	"github.com/monobilisim/monokit/common/healthdb"
	issues "github.com/monobilisim/monokit/common/redmine/issues"
	"github.com/rs/zerolog/log"
)

// Windows Server has no release to upgrade to within its version: Microsoft
// patches it, IIS, HTTP.sys and Remote Desktop with monthly cumulative updates
// that raise the build's revision (UBR). NVD records, for each CVE, the build
// that fixes it, so the CVEs listed for the running build are exactly the ones
// later cumulative updates fix.

// windowsHostInfo is the running Windows release.
type windowsHostInfo struct {
	ProductName      string
	DisplayVersion   string
	EditionID        string
	InstallationType string // "Server", "Server Core" or "Client"
	Build            int
	UBR              int
	IIS              bool // W3SVC is installed
	RDP              bool // Remote Desktop connections are allowed
}

func (i windowsHostInfo) version() string {
	return fmt.Sprintf("10.0.%d.%d", i.Build, i.UBR)
}

type windowsServerRelease struct {
	Name     string // display and app name
	CPE      string // NVD CPE product
	EOLCycle string // endoflife.date windows-server cycle
}

// windowsServerReleases maps the build number of each supported Windows
// Server release to its names.
var windowsServerReleases = map[int]windowsServerRelease{
	14393: {"Windows Server 2016", "windows_server_2016", "2016"},
	17763: {"Windows Server 2019", "windows_server_2019", "2019"},
	20348: {"Windows Server 2022", "windows_server_2022", "2022"},
	25398: {"Windows Server 23H2", "windows_server_2022_23h2", "23h2-ac"},
	26100: {"Windows Server 2025", "windows_server_2025", "2025"},
}

func windowsServerReleaseByName(name string) (windowsServerRelease, bool) {
	for _, rel := range windowsServerReleases {
		if rel.Name == name {
			return rel, true
		}
	}
	return windowsServerRelease{}, false
}

// windowsHost is what WindowsServerCheck detected, for the CVE check that
// runs later in the same process.
var windowsHost windowsHostInfo

const windowsServerStoreKey = "windows_server"

// WindowsServerCheck records the Windows Server build.
func WindowsServerCheck() {
	if runtime.GOOS != "windows" {
		return
	}
	info, err := windowsOSInfo()
	if err != nil {
		log.Error().Err(err).Msg("Failed to read the Windows version")
		addToVersionErrors(fmt.Errorf("Windows Server: %w", err))
		return
	}
	if !strings.HasPrefix(info.InstallationType, "Server") {
		log.Debug().Str("product", info.ProductName).Msg("Not a Windows Server; skipping its update check")
		return
	}
	rel, ok := windowsServerReleases[info.Build]
	if !ok {
		log.Warn().Str("product", info.ProductName).Int("build", info.Build).Msg("Unknown Windows Server build; skipping its update check")
		return
	}
	windowsHost = info
	recordVersion(rel.Name, windowsServerStoreKey, info.version())
}

// windowsUpdateState is the alarm state of the Windows Server check.
type windowsUpdateState struct {
	// NotifiedBuild is the build that fixes every CVE of the last alarm.
	NotifiedBuild string    `json:"notified_build"`
	NotifiedEOL   string    `json:"notified_eol"`
	AppVersion    string    `json:"app_version"`
	LastCheckTime time.Time `json:"last_check_time"`
}

// checkWindowsServer alarms when later cumulative updates fix CVEs of the
// running build: once for each newer fixing build, i.e. once per Patch
// Tuesday while the server stays behind. It closes the Redmine issue once no
// such CVE is left, and alarms once when the release is past its end of
// support.
func checkWindowsServer(client *http.Client, app AppVersion, rel windowsServerRelease) {
	current := app.NewVersion
	if current == "" {
		current = app.OldVersion
	}
	if current == "" {
		return
	}
	key := windowsServerStoreKey + "_eol"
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

	eolNote := ""
	if cycle, ok := fetchEOLCycle(client, "windows-server", rel.EOLCycle); ok {
		eolNote = cycleEOLNote(cycle, time.Now())
	}

	if !VersionCheckConfig.CVE.Disabled {
		res := fetchNVDAll(client, "o", "microsoft:"+rel.CPE, current)
		if res.Incomplete {
			// Keep the state so the next run asks again.
			log.Warn().Str("app", app.Name).Str("build", current).Msg("Could not get the full CVE list for this Windows build; retrying next run")
			return
		}
		fixable, target := windowsFixableCVEs(res.Items)

		switch {
		case len(fixable) == 0:
			issues.CheckUp(issueService, fmt.Sprintf("%s için %s %s sürümünde güncellemeyle kapanan bilinen CVE kalmadı, kapatılıyor.", monocommon.Config.Identifier, app.Name, current))
			state.NotifiedBuild = ""
		case target != state.NotifiedBuild:
			sendWindowsUpdateAlarm(app.Name, current, target, fixable, eolNote, issueService)
			state.NotifiedBuild = target
			if eolNote != "" {
				state.NotifiedEOL = rel.EOLCycle
			}
		}
	}

	if eolNote != "" && state.NotifiedEOL != rel.EOLCycle {
		monocommon.Alarm(fmt.Sprintf("[versionCheck - %s] [:warning:] End of life: %s %s", monocommon.Config.Identifier, app.Name, eolNote), "", "", false)
		state.NotifiedEOL = rel.EOLCycle
	}

	state.AppVersion = current
	state.LastCheckTime = time.Now()
	b, _ := json.Marshal(state)
	if err := healthdb.PutJSON("eol_alarm", key, string(b), nil, time.Now()); err != nil {
		log.Error().Err(err).Str("app", app.Name).Msg("Failed to save EOL alarm state")
	}
}

// windowsFixableCVEs keeps the CVEs a later build fixes and returns the build
// that fixes them all. CVEs NVD lists without a fixing build (configuration
// issues such as CVE-2013-3900) are dropped: no update closes them.
func windowsFixableCVEs(items []CVEItem) ([]CVEItem, string) {
	var fixable []CVEItem
	target := ""
	for _, item := range items {
		if item.FixedVersion == "" {
			continue
		}
		fixable = append(fixable, item)
		if target == "" || compareVersions(item.FixedVersion, target) > 0 {
			target = item.FixedVersion
		}
	}
	return fixable, target
}

var (
	iisCVERegex = regexp.MustCompile(`(?i)\bIIS\b|Internet Information Services|HTTP\.sys|HTTP Protocol Stack`)
	rdpCVERegex = regexp.MustCompile(`(?i)Remote Desktop`)
)

func countMatching(items []CVEItem, re *regexp.Regexp) int {
	n := 0
	for _, item := range items {
		if re.MatchString(item.Summary) {
			n++
		}
	}
	return n
}

// windowsRoleNotes names how many of the CVEs concern the roles this host
// runs, so an IIS or Remote Desktop host sees its own exposure.
func windowsRoleNotes(items []CVEItem) []string {
	var notes []string
	if windowsHost.IIS {
		if n := countMatching(items, iisCVERegex); n > 0 {
			notes = append(notes, fmt.Sprintf("IIS / HTTP.sys: %d", n))
		}
	}
	if windowsHost.RDP {
		if n := countMatching(items, rdpCVERegex); n > 0 {
			notes = append(notes, fmt.Sprintf("Remote Desktop: %d", n))
		}
	}
	return notes
}

func sendWindowsUpdateAlarm(appName, current, target string, fixable []CVEItem, eolNote, issueService string) {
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
	}
	if section := formatCVEAlarmSection(res, VersionCheckConfig.CVE.MaxItems); section != "" {
		msg += "\n" + section
	}

	subject := formatCVERedmineSubject(identifier, appName, current, target, len(fixable))
	description := formatCVERedmineDescription(identifier, appName, current, target, res)
	description += "\n\n**Çözüm:** Windows Update ile en son toplu güncellemeyi (cumulative update) kurun; build " + target + " ve sonrası bu CVE'lerin hepsini kapatır."
	if len(roleNotes) > 0 {
		description += "\n**Bu sunucudaki rollerle ilgili:** " + strings.Join(roleNotes, ", ")
	}
	issues.CheckDown(issueService, subject, description, true, 0)
	if id := issues.Show(issueService); id != "" {
		msg += "\n\nRedmine Issue: " + monocommon.GetRedmineDisplayUrl() + "/issues/" + id
	}

	log.Info().Str("app", appName).Str("build", current).Str("target", target).Int("cves", len(fixable)).Msg("Windows cumulative updates missing, sending alarm")
	monocommon.Alarm(msg, "", "", false)
}
