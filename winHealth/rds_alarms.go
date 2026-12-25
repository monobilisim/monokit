package winHealth

import (
	"strings"
	"time"

	"github.com/monobilisim/monokit/common"
	"github.com/monobilisim/monokit/common/healthdb"
	issues "github.com/monobilisim/monokit/common/redmine/issues"
	"github.com/rs/zerolog/log"
)

// Alarm and Redmine issue keys of the RDS licensing checks.
const (
	keyRDSSessionHost   = "rds_license"
	keyRDSLicenseServer = "rds_license_server"
	keyRDSCALs          = "rds_cals"
)

// alarmSink sends alarms. It is an interface so the alarm logic can be tested.
type alarmSink interface {
	// Down sends a down alarm; force sends it even if one is already active.
	Down(service, message string, force bool)
	Up(service, message string)
	Locked(service string) bool
}

type commonAlarms struct{}

func (commonAlarms) Down(service, message string, force bool) {
	common.AlarmCheckDown(service, message, force, "", "")
}

func (commonAlarms) Up(service, message string) { common.AlarmCheckUp(service, message, false) }

func (commonAlarms) Locked(service string) bool { return common.AlarmLocked(service) }

// issueSink opens and closes Redmine issues.
type issueSink interface {
	Down(service, subject, body string)
	Up(service, message string)
}

type redmineIssues struct{}

func (redmineIssues) Down(service, subject, body string) {
	issues.CheckDown(service, subject, body, false, 0)
}

func (redmineIssues) Up(service, message string) { issues.CheckUp(service, message) }

// store keeps what earlier runs alarmed.
type store interface {
	Get(key string) (string, bool)
	Put(key, value string)
	Delete(key string)
}

const stateModule = "winHealth"

type healthDBStore struct{}

func (healthDBStore) Get(key string) (string, bool) {
	v, _, _, found, err := healthdb.GetJSON(stateModule, key)
	if err != nil {
		log.Error().Err(err).Str("component", stateModule).Str("key", key).Msg("Failed to read state")
		return "", false
	}
	return v, found
}

func (healthDBStore) Put(key, value string) {
	if err := healthdb.PutJSON(stateModule, key, value, nil, time.Now()); err != nil {
		log.Error().Err(err).Str("component", stateModule).Str("key", key).Msg("Failed to save state")
	}
}

func (healthDBStore) Delete(key string) {
	if err := healthdb.Delete(stateModule, key); err != nil {
		log.Error().Err(err).Str("component", stateModule).Str("key", key).Msg("Failed to delete state")
	}
}

// rdsAlarms raises and recovers the RDS licensing alarms.
type rdsAlarms struct {
	identifier string
	limit      int
	now        time.Time
	st         store
	alarms     alarmSink
	issues     issueSink
}

// raise keeps one alarm per key: it goes out when the problem starts, again
// at once when sig changes (another or a more urgent problem), and otherwise
// repeats as alarms do.
func (r rdsAlarms) raise(key, sig, message, subject, body string) {
	stateKey := "sig:" + key
	prev, _ := r.st.Get(stateKey)
	r.alarms.Down(key, message, prev != "" && prev != sig)
	// Remember the problem only once the alarm went out, so a failed
	// delivery is retried on the next run.
	if r.alarms.Locked(key) && prev != sig {
		r.st.Put(stateKey, sig)
	}
	r.issues.Down(key, subject, body)
}

func (r rdsAlarms) recover(key, message string) {
	r.alarms.Up(key, message)
	r.issues.Up(key, message)
	if _, ok := r.st.Get("sig:" + key); ok {
		r.st.Delete("sig:" + key)
	}
}

// evaluate fills in the problems of info and alarms on them. A nil part (the
// host does not have that role) recovers the alarms of that part.
func (r rdsAlarms) evaluate(info *RDSInfo) {
	var sh *RDSSessionHost
	var ls *RDSLicenseServer
	if info != nil {
		sh, ls = info.SessionHost, info.LicenseServer
	}
	r.evaluateSessionHost(sh)
	r.evaluateLicenseServer(ls)
}

func (r rdsAlarms) evaluateSessionHost(sh *RDSSessionHost) {
	if sh == nil {
		r.recover(keyRDSSessionHost, sessionHostUpMessage(nil, nil))
		return
	}
	if sh.Error != "" {
		return
	}
	ps := sessionHostProblems(sh)
	level := sessionHostLevel(ps, sh.GraceDaysLeft, r.limit)
	sh.Problems = problemTexts(ps)
	sh.Alarm = level != graceLevelNone

	if !sh.Alarm {
		r.recover(keyRDSSessionHost, sessionHostUpMessage(sh, ps))
		return
	}
	subject, body := sessionHostIssue(r.identifier, sh, ps, level, r.limit)
	r.raise(keyRDSSessionHost, signature(level, ps),
		sessionHostDownMessage(sh, ps, level, r.limit), subject, body)
}

func (r rdsAlarms) evaluateLicenseServer(ls *RDSLicenseServer) {
	if ls == nil {
		msg := "This host is no longer an RD license server; it is not checked any more."
		r.recover(keyRDSLicenseServer, msg)
		r.recover(keyRDSCALs, msg)
		return
	}

	ps := licenseServerProblems(ls)
	ls.Problems = problemTexts(ps)
	if len(ps) > 0 {
		r.raise(keyRDSLicenseServer, signature(0, ps),
			"The RD license server on this host cannot issue RDS CALs: "+joinProblems(ps, false)+
				". Remote Desktop Session Hosts that use it refuse new sessions once their grace period is over.",
			r.identifier+" RD lisans sunucusu CAL veremiyor",
			"Bu sunucudaki RD lisans sunucusu RDS CAL veremiyor: "+joinProblems(ps, true)+
				".\n\nBu lisans sunucusunu kullanan Uzak Masaüstü Oturum Ana Bilgisayarları, ek süreleri dolduktan sonra yeni oturum açılmasına izin vermez.")
	} else if ls.Error == "" {
		r.recover(keyRDSLicenseServer, "The RD license server on this host can issue RDS CALs again.")
	}

	cps := calProblems(ls, r.limit, r.now)
	ls.CALProblems = problemTexts(cps)
	if len(cps) > 0 {
		lines := make([]string, 0, len(cps))
		for _, p := range cps {
			lines = append(lines, "- "+p.TR)
		}
		r.raise(keyRDSCALs, signature(0, cps),
			"RDS CALs on the license server of this host need attention: "+joinProblems(cps, false)+".",
			r.identifier+" RDS CAL lisansları tükeniyor veya süresi doluyor",
			"Bu sunucudaki RD lisans sunucusunun RDS CAL lisansları:\n"+strings.Join(lines, "\n"))
	} else if strings.EqualFold(ls.ServiceState, "Running") && ls.Error == "" {
		r.recover(keyRDSCALs, "RDS CALs on the license server of this host are fine again.")
	}
}

func rdsEnabled() bool {
	e := WinHealthConfig.License.Rds.Enabled
	return e == nil || *e
}

// licenseLimit is license.expiration_limit, which Main defaults to 30 days;
// the health API collects without running Main.
func licenseLimit() int {
	if WinHealthConfig.License.Expiration_Limit > 0 {
		return WinHealthConfig.License.Expiration_Limit
	}
	return 30
}
