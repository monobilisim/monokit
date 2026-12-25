package winHealth

import (
	"fmt"
	"sort"
	"strings"
	"time"
)

// RDS (Remote Desktop Services) licensing. A Remote Desktop Session Host lets
// users connect without client access licenses (CALs) only during a grace
// period of 120 days; after that every session needs a CAL from an RD license
// server, and without one new connections are refused. Administrators can
// still connect with mstsc /admin, so the outage hits users first.

// Win32_TerminalServiceSetting.TerminalServerMode of a Session Host. The
// other mode, RemoteAdmin, allows two administrative sessions and needs no
// CALs.
const tsModeAppServer = 1

// Win32_TerminalServiceSetting.LicensingType, numbered as the "Set the Remote
// Desktop licensing mode" policy numbers it.
const (
	licensingPersonal      = 0
	licensingRemoteAdmin   = 1
	licensingPerDevice     = 2
	licensingPerUser       = 4
	licensingNotConfigured = 5
	licensingAADPerUser    = 6
)

func licensingModeName(t uint32) string {
	switch t {
	case licensingPersonal:
		return "Personal Terminal Server"
	case licensingRemoteAdmin:
		return "Remote Desktop for Administration"
	case licensingPerDevice:
		return "Per Device"
	case licensingPerUser:
		return "Per User"
	case licensingNotConfigured:
		return "Not Configured"
	case licensingAADPerUser:
		return "AAD Per User"
	}
	return fmt.Sprintf("Unknown (%d)", t)
}

// sessionLicensing reports whether a licensing mode licenses user sessions.
func sessionLicensing(t uint32) bool {
	return t == licensingPerDevice || t == licensingPerUser || t == licensingAADPerUser
}

// TStoLSConnectivityStatus values of GetTStoLSConnectivityStatus, which the
// RD Licensing Diagnoser uses to tell whether a Session Host can get CALs
// from a license server.
var lsConnectivityNames = []string{
	"LS_CONNECTABLE_UNKNOWN",
	"LS_CONNECTABLE_VALID_WS08R2",
	"LS_CONNECTABLE_VALID_WS08",
	"LS_CONNECTABLE_BETA_RTM_MISMATCH",
	"LS_CONNECTABLE_LOWER_VERSION",
	"LS_CONNECTABLE_NOT_IN_TSCGROUP",
	"LS_NOT_CONNECTABLE",
	"LS_CONNECTABLE_UNKNOWN_VALIDITY",
	"LS_CONNECTABLE_BUT_ACCESS_DENIED",
	"LS_CONNECTABLE_VALID_WS08R2_VDI",
	"LS_CONNECTABLE_FEATURE_NOT_SUPPORTED",
	"LS_CONNECTABLE_VALID_LS",
}

const (
	lsUnknown          = 0
	lsValidWS08R2      = 1
	lsValidWS08        = 2
	lsBetaRTMMismatch  = 3
	lsLowerVersion     = 4
	lsNotInTSCGroup    = 5
	lsNotConnectable   = 6
	lsUnknownValidity  = 7
	lsAccessDenied     = 8
	lsValidWS08R2VDI   = 9
	lsFeatureNotSupp   = 10
	lsValidLS          = 11
	lsStatusNotChecked = 1 << 31 // set by us when the status could not be read
)

func lsConnectivityName(s uint32) string {
	if s == lsStatusNotChecked {
		return "not checked"
	}
	if int(s) < len(lsConnectivityNames) {
		return lsConnectivityNames[s]
	}
	return fmt.Sprintf("unknown status %d", s)
}

func lsConnectivityValid(s uint32) bool {
	return s == lsValidWS08R2 || s == lsValidWS08 || s == lsValidWS08R2VDI || s == lsValidLS
}

// lsConnectivityProblem words why a Session Host cannot use a license server,
// in English for the alarm and in Turkish for the Redmine issue.
func lsConnectivityProblem(s uint32) (en, tr string) {
	switch s {
	case lsNotConnectable:
		return "cannot be reached", "erişilemiyor"
	case lsNotInTSCGroup:
		return "does not let this host request CALs (this host is not in its Terminal Server Computers group)",
			"bu sunucunun CAL istemesine izin vermiyor (sunucu, Terminal Server Computers grubunda değil)"
	case lsAccessDenied:
		return "refuses this host (access denied)", "bu sunucuyu reddediyor (erişim engellendi)"
	case lsLowerVersion:
		return "runs an older Windows Server version than this host, so it cannot issue CALs for it",
			"bu sunucudan eski bir Windows Server sürümünde, bu sunucu için CAL veremez"
	case lsBetaRTMMismatch:
		return "is a pre-release (beta) license server", "yayın öncesi (beta) bir lisans sunucusu"
	case lsFeatureNotSupp:
		return "does not support the licensing this host needs", "bu sunucunun gerektirdiği lisanslamayı desteklemiyor"
	case lsStatusNotChecked:
		return "could not be checked", "kontrol edilemedi"
	}
	name := lsConnectivityName(s)
	return "is not usable (" + name + ")", "kullanılamıyor (" + name + ")"
}

// Win32_TSLicenseKeyPack.KeyPackType values that are not real CAL packs: the
// temporary licenses a license server hands out when it has no CAL to give,
// and the unlimited built-in pack every license server has.
const (
	keyPackTemporary = 4
	keyPackBuiltIn   = 6
)

// RDSInfo is the RDS licensing state of a host. A part is nil when the host
// does not have its role.
type RDSInfo struct {
	SessionHost   *RDSSessionHost   `json:"sessionHost,omitempty"`
	LicenseServer *RDSLicenseServer `json:"licenseServer,omitempty"`
}

// RDSSessionHost is the licensing state of a Remote Desktop Session Host.
type RDSSessionHost struct {
	LicensingType  uint32                 `json:"licensingType"`
	LicensingMode  string                 `json:"licensingMode"`
	LicenseServers []RDSLicenseServerLink `json:"licenseServers"`
	// GraceDaysLeft is -1 when it could not be read.
	GraceDaysLeft int `json:"graceDaysLeft"`
	// Error is set when the license servers could not be read; the state is
	// then not judged, and alarms stay as they were.
	Error string `json:"error,omitempty"`

	Problems []string `json:"problems,omitempty"`
	// Alarm is true when the problems are alarmed: the grace period ends
	// within the limit, or has ended.
	Alarm bool `json:"alarm"`
}

// RDSLicenseServerLink is a license server a Session Host is set to use.
type RDSLicenseServerLink struct {
	Name       string `json:"name"`
	Status     uint32 `json:"status"`
	StatusName string `json:"statusName"`
	Valid      bool   `json:"valid"`
}

// RDSLicenseServer is the state of the RD license server on this host.
type RDSLicenseServer struct {
	ServiceState string `json:"serviceState"`
	// Activated is nil when it could not be read.
	Activated *bool     `json:"activated,omitempty"`
	KeyPacks  []CALPack `json:"keyPacks,omitempty"`
	// TemporaryLicenses counts the temporary licenses issued to clients.
	TemporaryLicenses    int        `json:"temporaryLicenses"`
	FirstTemporaryExpiry *time.Time `json:"firstTemporaryExpiry,omitempty"`
	Error                string     `json:"error,omitempty"`

	Problems    []string `json:"problems,omitempty"`
	CALProblems []string `json:"calProblems,omitempty"`
}

// CALPack is a license key pack installed on a license server.
type CALPack struct {
	ID             uint32    `json:"id"`
	Type           uint32    `json:"type"`
	TypeAndModel   string    `json:"typeAndModel"` // e.g. "RDS Per User CAL"
	ProductVersion string    `json:"productVersion"`
	Total          uint32    `json:"total"`
	Available      uint32    `json:"available"`
	Issued         uint32    `json:"issued"`
	Expires        time.Time `json:"expires"`
}

// real reports whether the pack holds purchased CALs.
func (p CALPack) real() bool {
	return p.Type != keyPackTemporary && p.Type != keyPackBuiltIn && p.Total != ^uint32(0)
}

func (p CALPack) kind() string {
	kind := strings.TrimSpace(p.TypeAndModel)
	if kind == "" {
		kind = "RDS CAL"
	}
	if v := strings.TrimSpace(p.ProductVersion); v != "" {
		kind += " (" + v + ")"
	}
	return kind
}

// CALGroup is the CALs of one kind summed over their packs.
type CALGroup struct {
	Kind      string
	Total     uint32
	Available uint32
}

// calGroups sums the real packs by kind, in name order.
func calGroups(packs []CALPack) []CALGroup {
	byKind := map[string]*CALGroup{}
	var kinds []string
	for _, p := range packs {
		if !p.real() {
			continue
		}
		k := p.kind()
		g, ok := byKind[k]
		if !ok {
			g = &CALGroup{Kind: k}
			byKind[k] = g
			kinds = append(kinds, k)
		}
		g.Total += p.Total
		g.Available += p.Available
	}
	sort.Strings(kinds)
	out := make([]CALGroup, 0, len(kinds))
	for _, k := range kinds {
		out = append(out, *byKind[k])
	}
	return out
}

// rdsProblem is one thing wrong with RDS licensing.
type rdsProblem struct {
	// Code names the problem without the details that change from run to
	// run, so a new alarm goes out only when the problem itself changes.
	Code   string
	EN, TR string
}

func problemTexts(ps []rdsProblem) []string {
	out := make([]string, 0, len(ps))
	for _, p := range ps {
		out = append(out, p.EN)
	}
	return out
}

// sessionHostProblems lists why a Session Host cannot license its sessions.
func sessionHostProblems(sh *RDSSessionHost) []rdsProblem {
	var ps []rdsProblem
	switch {
	case sh.LicensingType == licensingNotConfigured:
		ps = append(ps, rdsProblem{"mode", "the licensing mode is not set", "lisanslama modu ayarlanmamış"})
	case !sessionLicensing(sh.LicensingType):
		ps = append(ps, rdsProblem{"mode",
			fmt.Sprintf("the licensing mode is %s, which does not license user sessions", sh.LicensingMode),
			fmt.Sprintf("lisanslama modu %s, bu mod kullanıcı oturumlarını lisanslamaz", sh.LicensingMode)})
	}

	if len(sh.LicenseServers) == 0 {
		return append(ps, rdsProblem{"noserver", "no license server is set", "lisans sunucusu ayarlanmamış"})
	}
	for _, s := range sh.LicenseServers {
		if s.Valid {
			// One usable license server is enough.
			return ps
		}
	}
	for _, s := range sh.LicenseServers {
		en, tr := lsConnectivityProblem(s.Status)
		ps = append(ps, rdsProblem{
			Code: fmt.Sprintf("server:%s:%d", strings.ToLower(s.Name), s.Status),
			EN:   fmt.Sprintf("license server %s %s", s.Name, en),
			TR:   fmt.Sprintf("%s lisans sunucusu %s", s.Name, tr),
		})
	}
	return ps
}

// Session Host alarm levels, from least to most urgent.
const (
	graceLevelNone   = 0
	graceLevelEnding = 1
	graceLevelEnded  = 2
)

// sessionHostLevel says how urgent the problems of a Session Host are. They
// are harmless while the grace period lasts longer than limit days, so they
// are only shown then; a grace period that could not be read is treated as
// ending.
func sessionHostLevel(problems []rdsProblem, graceDays, limit int) int {
	switch {
	case len(problems) == 0:
		return graceLevelNone
	case graceDays == 0:
		return graceLevelEnded
	case graceDays < 0 || graceDays < limit:
		return graceLevelEnding
	}
	return graceLevelNone
}

func joinProblems(ps []rdsProblem, tr bool) string {
	texts := make([]string, 0, len(ps))
	for _, p := range ps {
		if tr {
			texts = append(texts, p.TR)
		} else {
			texts = append(texts, p.EN)
		}
	}
	return strings.Join(texts, "; ")
}

func sessionHostDownMessage(sh *RDSSessionHost, ps []rdsProblem, level, limit int) string {
	var b strings.Builder
	fmt.Fprintf(&b, "RDS licensing of this Remote Desktop Session Host is not working: %s.", joinProblems(ps, false))
	switch {
	case level == graceLevelEnded:
		b.WriteString(" The licensing grace period has ended, so users cannot open new Remote Desktop sessions (administrators can still connect with mstsc /admin).")
	case sh.GraceDaysLeft < 0:
		b.WriteString(" The licensing grace period could not be read; when it ends, users can no longer connect over Remote Desktop.")
	default:
		fmt.Fprintf(&b, " The licensing grace period ends in %s (alarm at %d days); after that, users can no longer connect over Remote Desktop (administrators can still connect with mstsc /admin).",
			formatDays(sh.GraceDaysLeft), limit)
	}
	return b.String()
}

func sessionHostIssue(identifier string, sh *RDSSessionHost, ps []rdsProblem, level, limit int) (subject, body string) {
	if level == graceLevelEnded {
		subject = identifier + " RDS lisans ek süresi doldu, kullanıcılar Uzak Masaüstü ile bağlanamıyor"
	} else if sh.GraceDaysLeft >= 0 {
		subject = fmt.Sprintf("%s RDS lisans ek süresi %d gün içinde bitiyor", identifier, sh.GraceDaysLeft)
	} else {
		subject = identifier + " RDS lisanslaması yapılandırılmamış"
	}

	var b strings.Builder
	fmt.Fprintf(&b, "Bu Uzak Masaüstü Oturum Ana Bilgisayarının (RD Session Host) RDS lisanslaması çalışmıyor: %s.\n\n", joinProblems(ps, true))
	fmt.Fprintf(&b, "Lisanslama modu: %s\n", sh.LicensingMode)
	if len(sh.LicenseServers) == 0 {
		b.WriteString("Lisans sunucuları: yok\n")
	} else {
		for _, s := range sh.LicenseServers {
			fmt.Fprintf(&b, "Lisans sunucusu: %s (%s)\n", s.Name, s.StatusName)
		}
	}
	switch {
	case sh.GraceDaysLeft == 0:
		b.WriteString("Ek süre: doldu\n")
	case sh.GraceDaysLeft > 0:
		fmt.Fprintf(&b, "Ek süre: %d gün kaldı (alarm limiti %d gün)\n", sh.GraceDaysLeft, limit)
	default:
		b.WriteString("Ek süre: okunamadı\n")
	}
	b.WriteString("\nEk süre dolduktan sonra kullanıcılar Uzak Masaüstü ile bağlanamaz; yöneticiler yalnızca mstsc /admin ile bağlanabilir.")
	return subject, b.String()
}

func sessionHostUpMessage(sh *RDSSessionHost, problems []rdsProblem) string {
	if sh == nil {
		return "This host is no longer a Remote Desktop Session Host; its RDS licensing is not checked any more."
	}
	if len(problems) > 0 {
		// The grace period was extended (e.g. the role was reinstalled).
		return fmt.Sprintf("RDS licensing of this Remote Desktop Session Host is still incomplete (%s), but its grace period lasts %s more.",
			joinProblems(problems, false), formatDays(sh.GraceDaysLeft))
	}
	var valid []string
	for _, s := range sh.LicenseServers {
		if s.Valid {
			valid = append(valid, s.Name)
		}
	}
	return fmt.Sprintf("RDS licensing of this Remote Desktop Session Host works again: %s mode, license server %s.",
		sh.LicensingMode, strings.Join(valid, ", "))
}

// licenseServerProblems lists why the license server cannot issue CALs.
func licenseServerProblems(ls *RDSLicenseServer) []rdsProblem {
	if !strings.EqualFold(ls.ServiceState, "Running") {
		return []rdsProblem{{"service",
			fmt.Sprintf("the Remote Desktop Licensing service (TermServLicensing) is %s", ls.ServiceState),
			fmt.Sprintf("Remote Desktop Licensing hizmeti (TermServLicensing) %s durumda", ls.ServiceState)}}
	}
	if ls.Error != "" {
		// Nothing below can be judged from a failed read.
		return nil
	}
	var ps []rdsProblem
	if ls.Activated != nil && !*ls.Activated {
		ps = append(ps, rdsProblem{"activation",
			"it is not activated, so it can only issue temporary licenses",
			"etkinleştirilmemiş, yalnızca geçici lisans verebilir"})
	}
	if len(calGroups(ls.KeyPacks)) == 0 {
		ps = append(ps, rdsProblem{"nocals", "no RDS CALs are installed", "hiç RDS CAL yüklü değil"})
	}
	return ps
}

// calProblems lists CALs that are used up or about to expire, and temporary
// licenses, which clients get only when no CAL could be issued to them.
func calProblems(ls *RDSLicenseServer, limit int, now time.Time) []rdsProblem {
	if !strings.EqualFold(ls.ServiceState, "Running") || ls.Error != "" {
		return nil
	}
	var ps []rdsProblem
	for _, g := range calGroups(ls.KeyPacks) {
		if g.Available == 0 {
			ps = append(ps, rdsProblem{
				Code: "used:" + g.Kind,
				EN:   fmt.Sprintf("all %d %s are issued", g.Total, g.Kind),
				TR:   fmt.Sprintf("%d adet %s lisansının tamamı dağıtılmış", g.Total, g.Kind),
			})
		}
	}
	for _, p := range ls.KeyPacks {
		if !p.real() || p.Expires.IsZero() {
			continue
		}
		days := int(p.Expires.Sub(now).Hours() / 24)
		date := p.Expires.Format("2006-01-02")
		switch {
		case !p.Expires.After(now):
			ps = append(ps, rdsProblem{
				Code: fmt.Sprintf("expired:%d", p.ID),
				EN:   fmt.Sprintf("CAL pack %d (%d %s) expired on %s", p.ID, p.Total, p.kind(), date),
				TR:   fmt.Sprintf("%d numaralı CAL paketinin (%d adet %s) süresi %s tarihinde doldu", p.ID, p.Total, p.kind(), date),
			})
		case days < limit:
			ps = append(ps, rdsProblem{
				Code: fmt.Sprintf("expiring:%d", p.ID),
				EN:   fmt.Sprintf("CAL pack %d (%d %s) expires in %s, on %s", p.ID, p.Total, p.kind(), formatDays(days), date),
				TR:   fmt.Sprintf("%d numaralı CAL paketinin (%d adet %s) süresi %d gün içinde, %s tarihinde doluyor", p.ID, p.Total, p.kind(), days, date),
			})
		}
	}
	if ls.TemporaryLicenses > 0 {
		en := fmt.Sprintf("%d clients hold temporary licenses because no CAL could be issued to them", ls.TemporaryLicenses)
		tr := fmt.Sprintf("%d istemciye CAL verilemediği için geçici lisans verilmiş", ls.TemporaryLicenses)
		if t := ls.FirstTemporaryExpiry; t != nil {
			days := int(t.Sub(now).Hours() / 24)
			en += fmt.Sprintf("; the first expires in %s, on %s, and that client is then refused", formatDays(days), t.Format("2006-01-02"))
			tr += fmt.Sprintf("; ilki %d gün içinde, %s tarihinde doluyor ve o istemci bağlanamayacak", days, t.Format("2006-01-02"))
		}
		ps = append(ps, rdsProblem{Code: "temporary", EN: en, TR: tr})
	}
	return ps
}

func formatDays(days int) string {
	switch {
	case days <= 0:
		return "less than a day"
	case days == 1:
		return "1 day"
	}
	return fmt.Sprintf("%d days", days)
}

func signature(level int, ps []rdsProblem) string {
	codes := make([]string, 0, len(ps))
	for _, p := range ps {
		codes = append(codes, p.Code)
	}
	sort.Strings(codes)
	return fmt.Sprintf("%d|%s", level, strings.Join(codes, ","))
}
