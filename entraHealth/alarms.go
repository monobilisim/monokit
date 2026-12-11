package entraHealth

import (
	"encoding/json"
	"fmt"
	"math"
	"strings"
	"time"

	"github.com/monobilisim/monokit/common"
)

// Expiry alarm levels. A level is the notify mark the secret has reached;
// lower is more urgent, so a new alarm is due whenever the level drops.
const (
	levelNone    = math.MaxInt32
	levelExpired = -1
)

// alarmSink sends alarms. It is an interface so the alarm logic can be tested.
type alarmSink interface {
	// Down sends a down alarm; force sends it even if one is already active.
	Down(service, message string, force bool)
	Up(service, message string)
	Locked(service string) bool
	Clear(service string)
}

type commonAlarms struct{}

func (commonAlarms) Down(service, message string, force bool) {
	common.AlarmCheckDown(service, message, force, "", "")
}

func (commonAlarms) Up(service, message string) {
	common.AlarmCheckUp(service, message, false)
}

func (commonAlarms) Locked(service string) bool { return common.AlarmLocked(service) }

func (commonAlarms) Clear(service string) { common.ClearAlarmState(service) }

// notifyState records the most urgent expiry alarm delivered for a secret.
type notifyState struct {
	// ExpiresAt identifies the secret the level belongs to: a different value
	// means the secret was replaced. Empty when the expiry date is unknown.
	ExpiresAt string `json:"expires_at"`
	Level     int    `json:"level"`
}

type expiryAction int

const (
	actionNone expiryAction = iota
	actionAlarm
	actionRecover
)

func alarmKey(name, kind string) string {
	return "entraHealth_" + name + "_" + kind
}

// expiryLevel returns the alarm level for a secret with daysLeft days to go.
func expiryLevel(daysLeft int, expired bool, notifyDays []int) int {
	if expired {
		return levelExpired
	}
	level := levelNone
	for _, d := range notifyDays {
		if daysLeft <= d && d < level {
			level = d
		}
	}
	return level
}

// decideExpiry compares this run's level with the last one alarmed.
func decideExpiry(prev *notifyState, level int, expiresAt string) expiryAction {
	prevLevel := levelNone
	if prev != nil {
		prevLevel = prev.Level
		if prev.ExpiresAt != "" && expiresAt != "" && prev.ExpiresAt != expiresAt {
			// A new secret starts from scratch.
			prevLevel = levelNone
		}
	}
	if level == levelNone {
		if prev != nil {
			return actionRecover
		}
		return actionNone
	}
	if level < prevLevel {
		return actionAlarm
	}
	return actionNone
}

// derive fills in DaysLeft and Status for now and returns the expiry level.
func derive(r *AppResult, notifyDays []int, now time.Time) int {
	expired := r.Expired
	daysLeft := 0
	r.DaysLeft = nil
	if r.ExpiresAt != nil {
		left := r.ExpiresAt.Sub(now)
		if left <= 0 {
			expired = true
		}
		daysLeft = int(left / (24 * time.Hour))
		r.DaysLeft = &daysLeft
	}

	level := levelNone
	if r.expiryKnown() && !r.NeverExpires {
		level = expiryLevel(daysLeft, expired, notifyDays)
	}

	switch {
	case level == levelExpired:
		r.Status = StatusExpired
	case r.Problem != "":
		r.Status = StatusError
	case level != levelNone:
		r.Status = StatusExpiring
	default:
		r.Status = StatusValid
	}
	return level
}

func evaluateAlarms(r *AppResult, level int, st store, alarms alarmSink) {
	checkKey := alarmKey(r.Name, "check")
	if r.Problem != "" {
		alarms.Down(checkKey, checkFailedMessage(r), false)
	} else {
		alarms.Up(checkKey, fmt.Sprintf("Microsoft client secret for %s can be checked again.", r.Name))
	}
	evaluateExpiry(r, level, st, alarms)
}

func evaluateExpiry(r *AppResult, level int, st store, alarms alarmSink) {
	key := alarmKey(r.Name, "expiry")
	stateKey := notifyPrefix + r.Name

	if !r.expiryKnown() {
		if r.Problem != "" {
			// Unknown this time: leave any active alarm as it is.
			return
		}
		// The app is checked but its expiry is not tracked (on-prem without
		// expires_at), so nothing can be pending.
		alarms.Clear(key)
		st.Delete(stateKey)
		return
	}

	prev := loadNotifyState(st, stateKey)
	stamp := expiryStamp(r)
	switch decideExpiry(prev, level, stamp) {
	case actionAlarm:
		alarms.Down(key, expiryMessage(r, level), true)
		// Advance only once the alarm went out, so a failed delivery is
		// retried on the next run.
		if alarms.Locked(key) {
			if stamp == "" && prev != nil {
				stamp = prev.ExpiresAt
			}
			saveNotifyState(st, stateKey, notifyState{ExpiresAt: stamp, Level: level})
		}
	case actionRecover:
		alarms.Up(key, renewedMessage(r))
		st.Delete(stateKey)
	}
}

func expiryStamp(r *AppResult) string {
	switch {
	case r.NeverExpires:
		return "never"
	case r.ExpiresAt != nil:
		return r.ExpiresAt.UTC().Format(time.RFC3339)
	}
	return ""
}

func loadNotifyState(st store, key string) *notifyState {
	raw, _, found := st.Get(key)
	if !found {
		return nil
	}
	var s notifyState
	if err := json.Unmarshal([]byte(raw), &s); err != nil {
		return nil
	}
	return &s
}

func saveNotifyState(st store, key string, s notifyState) {
	data, err := json.Marshal(s)
	if err != nil {
		return
	}
	st.Put(key, string(data), nil)
}

// cleanupStale forgets state and alarms of apps no longer in the config, so
// they cannot linger as active alarms that never recover.
func cleanupStale(st store, alarms alarmSink, names map[string]bool) {
	for _, k := range st.Keys() {
		for _, prefix := range []string{resultPrefix, notifyPrefix} {
			name, ok := strings.CutPrefix(k, prefix)
			if !ok || names[name] {
				continue
			}
			st.Delete(k)
			alarms.Clear(alarmKey(name, "check"))
			alarms.Clear(alarmKey(name, "expiry"))
		}
	}
}

func checkFailedMessage(r *AppResult) string {
	return fmt.Sprintf("Cannot check the Microsoft client secret for %s (client %s, %s): %s",
		r.Name, r.ClientID, r.Endpoint, r.Problem)
}

func expiryMessage(r *AppResult, level int) string {
	var b strings.Builder
	if level == levelExpired {
		fmt.Fprintf(&b, "Microsoft client secret for %s has expired", r.Name)
		if r.ExpiresAt != nil {
			fmt.Fprintf(&b, " (%s)", formatTime(*r.ExpiresAt))
		}
		b.WriteString(".")
		if r.TokenOK {
			b.WriteString(" The token endpoint still accepts it, so expires_at in entra.yml may be wrong.")
		}
	} else {
		fmt.Fprintf(&b, "Microsoft client secret for %s expires in %s (%s).",
			r.Name, formatDays(*r.DaysLeft), formatTime(*r.ExpiresAt))
	}
	b.WriteString("\n")
	b.WriteString(describeApp(r))
	b.WriteString("\nCreate a new client secret (Entra ID: App registrations > Certificates & secrets), then update the services that use it and entra.yml.")
	return b.String()
}

func renewedMessage(r *AppResult) string {
	if r.NeverExpires {
		return fmt.Sprintf("Microsoft client secret for %s was replaced and no longer expires.", r.Name)
	}
	if r.ExpiresAt != nil && r.DaysLeft != nil {
		return fmt.Sprintf("Microsoft client secret for %s is no longer close to expiry: it expires on %s (%s left).",
			r.Name, formatTime(*r.ExpiresAt), formatDays(*r.DaysLeft))
	}
	return fmt.Sprintf("Microsoft client secret for %s is no longer close to expiry.", r.Name)
}

func describeApp(r *AppResult) string {
	var lines []string
	app := "Client ID: " + r.ClientID
	if r.AppName != "" {
		app = "App: " + r.AppName + " (client " + r.ClientID + ")"
	}
	lines = append(lines, app)
	if r.SecretName != "" || r.SecretHint != "" {
		var parts []string
		if r.SecretName != "" {
			parts = append(parts, r.SecretName)
		}
		if r.SecretHint != "" {
			parts = append(parts, "(value starts with "+r.SecretHint+")")
		}
		lines = append(lines, "Secret: "+strings.Join(parts, " "))
	}
	switch r.ExpirySource {
	case SourceGraph:
		lines = append(lines, "Expiry read from Microsoft Graph")
	case SourceConfig:
		lines = append(lines, "Expiry taken from expires_at in entra.yml")
	}
	if r.Note != "" {
		lines = append(lines, "Note: "+r.Note)
	}
	return strings.Join(lines, "\n")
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

func formatTime(t time.Time) string {
	return t.UTC().Format("2006-01-02 15:04 UTC")
}
