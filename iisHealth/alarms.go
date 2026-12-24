package iisHealth

import (
	"encoding/json"
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/monobilisim/monokit/common"
	"github.com/monobilisim/monokit/common/healthdb"
	"github.com/rs/zerolog/log"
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

// store keeps what earlier runs saw and alarmed.
type store interface {
	Get(key string) (string, bool)
	Put(key, value string)
	Delete(key string)
}

const stateModule = "iisHealth"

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

// Alarm keys.
const (
	keyConfig  = "iisHealth_config"
	keyRead    = "iisHealth_read"
	keyService = "iisHealth_service"
)

func poolKey(name string) string { return "iisHealth_apppool_" + name }
func siteKey(name string) string { return "iisHealth_site_" + name }
func certKey(endpoint string) string {
	return "iisHealth_cert_" + strings.TrimPrefix(endpoint, "https://")
}
func certCheckKey(endpoint string) string {
	return "iisHealth_certcheck_" + strings.TrimPrefix(endpoint, "https://")
}

// State keys.
const (
	seenStateKey   = "seen"
	certLevelState = "certlevel:"
)

// seenState lists the objects the last run alarmed on, so the alarms of an
// object removed from IIS can be closed instead of staying active forever.
type seenState struct {
	AppPools []string `json:"appPools,omitempty"`
	Sites    []string `json:"sites,omitempty"`
	Certs    []string `json:"certs,omitempty"`
}

// running reports whether an IIS state means the object serves requests.
func running(state string) bool {
	return strings.EqualFold(state, "Started") || strings.EqualFold(state, "Starting")
}

// markPools decides which pools are down when they should be serving: a
// stopped pool is alarmed unless it is excluded, IIS is set not to start it,
// or no application uses it.
func markPools(pools []AppPool, cfg Config) {
	for i := range pools {
		p := &pools[i]
		p.Excluded = matchesAny(p.Name, cfg.ExcludeAppPools)
		p.Alarm = !running(p.State) && p.AutoStart && len(p.Apps) > 0 && !p.Excluded
	}
}

// markSites decides which sites are down when they should be serving.
func markSites(sites []Site, cfg Config) {
	for i := range sites {
		s := &sites[i]
		s.Excluded = matchesAny(s.Name, cfg.ExcludeSites)
		s.Alarm = !running(s.State) && s.ServerAutoStart && !s.Excluded
	}
}

// evaluateServices alarms when W3SVC or WAS is not running, unless W3SVC is
// disabled, which means IIS is meant to be off. It reports whether each runs.
func evaluateServices(services []ServiceInfo, alarms alarmSink) (w3svc, was bool) {
	var w3svcDisabled bool
	var down []string
	for _, s := range services {
		switch s.Name {
		case "W3SVC":
			w3svc = s.running()
			w3svcDisabled = s.disabled()
		case "WAS":
			was = s.running()
		}
		if s.Installed && !s.running() {
			state := s.State
			if s.disabled() {
				state += ", disabled"
			}
			down = append(down, fmt.Sprintf("%s (%s) is %s", s.Name, s.DisplayName, state))
		}
	}

	if len(down) > 0 && !w3svcDisabled {
		alarms.Down(keyService, "IIS is not serving requests: "+strings.Join(down, "; ")+".", false)
	} else {
		alarms.Up(keyService, "IIS services W3SVC and WAS are running again.")
	}
	return w3svc, was
}

func evaluatePools(pools []AppPool, alarms alarmSink) {
	for _, p := range pools {
		if p.Alarm {
			alarms.Down(poolKey(p.Name), poolDownMessage(p), false)
		} else {
			alarms.Up(poolKey(p.Name), poolUpMessage(p))
		}
	}
}

func evaluateSites(sites []Site, alarms alarmSink) {
	for _, s := range sites {
		if s.Alarm {
			alarms.Down(siteKey(s.Name), siteDownMessage(s), false)
		} else {
			alarms.Up(siteKey(s.Name), siteUpMessage(s))
		}
	}
}

// Certificate alarm levels, from least to most urgent.
const (
	certLevelNone     = 0
	certLevelExpiring = 1
	certLevelExpired  = 2
)

func certLevel(c CertInfo) int {
	switch c.Status {
	case CertExpired:
		return certLevelExpired
	case CertExpiring:
		return certLevelExpiring
	}
	return certLevelNone
}

// evaluateCerts alarms once when a certificate comes close to expiry and once
// more when it expires, and recovers when it is renewed. A certificate that
// cannot be read has an alarm of its own and leaves the expiry alarm as it is.
func evaluateCerts(certs []CertInfo, expiryDays int, st store, alarms alarmSink) {
	for _, c := range certs {
		if c.Status == CertError {
			alarms.Down(certCheckKey(c.Endpoint), certCheckMessage(c), false)
			continue
		}
		alarms.Up(certCheckKey(c.Endpoint), fmt.Sprintf("The TLS certificate of %s can be read again.", c.Endpoint))

		stateKey := certLevelState + c.Endpoint
		prev := certLevelNone
		if v, ok := st.Get(stateKey); ok {
			fmt.Sscanf(v, "%d", &prev)
		}
		level := certLevel(c)

		switch {
		case level == certLevelNone:
			if prev != certLevelNone {
				alarms.Up(certKey(c.Endpoint), certRenewedMessage(c))
				st.Delete(stateKey)
			}
		case level != prev:
			// Worse than last time, or a replacement that is again close to
			// expiry: either way it needs a new alarm.
			alarms.Down(certKey(c.Endpoint), certExpiryMessage(c, expiryDays, prev > level), true)
			// Remember the level only once the alarm went out, so a failed
			// delivery is retried on the next run.
			if alarms.Locked(certKey(c.Endpoint)) {
				st.Put(stateKey, fmt.Sprint(level))
			}
		}
	}
}

// closeRemoved closes the alarms of pools, sites and certificates that earlier
// runs saw but this one did not. A nil list means that kind was not checked
// this run, so what was seen before is kept.
func closeRemoved(pools []AppPool, sites []Site, certs []CertInfo, st store, alarms alarmSink) {
	var prev seenState
	if v, ok := st.Get(seenStateKey); ok {
		_ = json.Unmarshal([]byte(v), &prev)
	}
	next := prev

	if pools != nil {
		next.AppPools = names(len(pools), func(i int) string { return pools[i].Name })
		for _, name := range missing(prev.AppPools, next.AppPools) {
			alarms.Up(poolKey(name), fmt.Sprintf("IIS application pool %s was removed.", name))
		}
	}
	if sites != nil {
		next.Sites = names(len(sites), func(i int) string { return sites[i].Name })
		for _, name := range missing(prev.Sites, next.Sites) {
			alarms.Up(siteKey(name), fmt.Sprintf("IIS site %s was removed.", name))
		}
	}
	if certs != nil {
		next.Certs = names(len(certs), func(i int) string { return certs[i].Endpoint })
		for _, ep := range missing(prev.Certs, next.Certs) {
			msg := fmt.Sprintf("The TLS certificate of %s is no longer checked: its binding was removed, or its site stopped or was excluded.", ep)
			alarms.Up(certKey(ep), msg)
			alarms.Up(certCheckKey(ep), msg)
			st.Delete(certLevelState + ep)
		}
	}

	if data, err := json.Marshal(next); err == nil {
		st.Put(seenStateKey, string(data))
	}
}

func names(n int, name func(int) string) []string {
	out := make([]string, 0, n)
	for i := range n {
		out = append(out, name(i))
	}
	sort.Strings(out)
	return out
}

// missing returns the entries of prev that are not in cur.
func missing(prev, cur []string) []string {
	have := make(map[string]bool, len(cur))
	for _, c := range cur {
		have[c] = true
	}
	var out []string
	for _, p := range prev {
		if !have[p] {
			out = append(out, p)
		}
	}
	return out
}

func poolDownMessage(p AppPool) string {
	var b strings.Builder
	fmt.Fprintf(&b, "IIS application pool %s is %s. Its applications answer with 503 Service Unavailable: %s.",
		p.Name, p.State, listShort(p.Apps, 5))
	if p.LastEvent != nil {
		fmt.Fprintf(&b, "\nLast WAS event (%d, %s): %s", p.LastEvent.ID,
			p.LastEvent.Time.Local().Format("2006-01-02 15:04"), p.LastEvent.Message)
	}
	return b.String()
}

func poolUpMessage(p AppPool) string {
	switch {
	case running(p.State):
		return fmt.Sprintf("IIS application pool %s is %s again.", p.Name, p.State)
	case p.Excluded:
		return fmt.Sprintf("IIS application pool %s is excluded in iis.yml and is no longer alarmed.", p.Name)
	case !p.AutoStart:
		return fmt.Sprintf("IIS application pool %s is set not to start (autoStart false) and is no longer alarmed.", p.Name)
	}
	return fmt.Sprintf("IIS application pool %s no longer serves any application.", p.Name)
}

func siteDownMessage(s Site) string {
	bindings := make([]string, 0, len(s.Bindings))
	for _, b := range s.Bindings {
		bindings = append(bindings, b.String())
	}
	if len(bindings) == 0 {
		return fmt.Sprintf("IIS site %s is %s.", s.Name, s.State)
	}
	return fmt.Sprintf("IIS site %s is %s (bindings: %s).", s.Name, s.State, listShort(bindings, 5))
}

func siteUpMessage(s Site) string {
	switch {
	case running(s.State):
		return fmt.Sprintf("IIS site %s is %s again.", s.Name, s.State)
	case s.Excluded:
		return fmt.Sprintf("IIS site %s is excluded in iis.yml and is no longer alarmed.", s.Name)
	}
	return fmt.Sprintf("IIS site %s is set not to start (serverAutoStart false) and is no longer alarmed.", s.Name)
}

func certCheckMessage(c CertInfo) string {
	return fmt.Sprintf("Cannot read the TLS certificate of %s (site %s, connecting to %s): %s",
		c.Endpoint, strings.Join(c.Sites, ", "), c.Address, c.Problem)
}

func certExpiryMessage(c CertInfo, expiryDays int, replaced bool) string {
	var b strings.Builder
	switch {
	case c.Status == CertExpired:
		fmt.Fprintf(&b, "The TLS certificate of %s (site %s) has expired on %s.",
			c.Endpoint, strings.Join(c.Sites, ", "), formatTime(*c.NotAfter))
	case replaced:
		fmt.Fprintf(&b, "The TLS certificate of %s (site %s) was replaced, but the new one also expires in %s, on %s.",
			c.Endpoint, strings.Join(c.Sites, ", "), formatDays(*c.DaysLeft), formatTime(*c.NotAfter))
	default:
		fmt.Fprintf(&b, "The TLS certificate of %s (site %s) expires in %s, on %s (alarm at %d days).",
			c.Endpoint, strings.Join(c.Sites, ", "), formatDays(*c.DaysLeft), formatTime(*c.NotAfter), expiryDays)
	}
	fmt.Fprintf(&b, "\nSubject: %s\nIssuer: %s", c.Subject, c.Issuer)
	return b.String()
}

func certRenewedMessage(c CertInfo) string {
	return fmt.Sprintf("The TLS certificate of %s (site %s) was renewed: it expires in %s, on %s.",
		c.Endpoint, strings.Join(c.Sites, ", "), formatDays(*c.DaysLeft), formatTime(*c.NotAfter))
}

// listShort joins items, naming at most max of them.
func listShort(items []string, max int) string {
	if len(items) <= max {
		return strings.Join(items, ", ")
	}
	return fmt.Sprintf("%s and %d more", strings.Join(items[:max], ", "), len(items)-max)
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
