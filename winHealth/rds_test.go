package winHealth

import (
	"reflect"
	"strings"
	"testing"
	"time"
)

type alarmCall struct {
	Kind    string // down or up
	Key     string
	Message string
	Force   bool
}

type fakeAlarms struct {
	calls   []alarmCall
	locked  map[string]bool
	deliver bool
}

func newFakeAlarms() *fakeAlarms { return &fakeAlarms{locked: map[string]bool{}, deliver: true} }

func (f *fakeAlarms) Down(key, message string, force bool) {
	f.calls = append(f.calls, alarmCall{"down", key, message, force})
	f.locked[key] = f.deliver
}

func (f *fakeAlarms) Up(key, message string) {
	f.calls = append(f.calls, alarmCall{"up", key, message, false})
	delete(f.locked, key)
}

func (f *fakeAlarms) Locked(key string) bool { return f.locked[key] }

// downs returns the down alarms for key.
func (f *fakeAlarms) downs(key string) []alarmCall {
	var out []alarmCall
	for _, c := range f.calls {
		if c.Kind == "down" && c.Key == key {
			out = append(out, c)
		}
	}
	return out
}

func (f *fakeAlarms) ups(key string) []alarmCall {
	var out []alarmCall
	for _, c := range f.calls {
		if c.Kind == "up" && c.Key == key {
			out = append(out, c)
		}
	}
	return out
}

type issueCall struct {
	Kind, Key, Subject, Body string
}

type fakeIssues struct{ calls []issueCall }

func (f *fakeIssues) Down(key, subject, body string) {
	f.calls = append(f.calls, issueCall{"down", key, subject, body})
}

func (f *fakeIssues) Up(key, message string) {
	f.calls = append(f.calls, issueCall{"up", key, "", message})
}

func (f *fakeIssues) last(kind, key string) issueCall {
	for i := len(f.calls) - 1; i >= 0; i-- {
		if f.calls[i].Kind == kind && f.calls[i].Key == key {
			return f.calls[i]
		}
	}
	return issueCall{}
}

type memStore map[string]string

func (m memStore) Get(key string) (string, bool) { v, ok := m[key]; return v, ok }
func (m memStore) Put(key, value string)         { m[key] = value }
func (m memStore) Delete(key string)             { delete(m, key) }

var testNow = time.Date(2026, 12, 25, 12, 0, 0, 0, time.UTC)

type rdsHarness struct {
	alarms *fakeAlarms
	issues *fakeIssues
	st     memStore
}

func newRDSHarness() *rdsHarness {
	return &rdsHarness{alarms: newFakeAlarms(), issues: &fakeIssues{}, st: memStore{}}
}

func (h *rdsHarness) run(info *RDSInfo) {
	rdsAlarms{identifier: "host1", limit: 30, now: testNow, st: h.st, alarms: h.alarms, issues: h.issues}.evaluate(info)
}

func sessionHost(licensingType uint32, grace int, servers ...RDSLicenseServerLink) *RDSSessionHost {
	return &RDSSessionHost{
		LicensingType:  licensingType,
		LicensingMode:  licensingModeName(licensingType),
		LicenseServers: servers,
		GraceDaysLeft:  grace,
	}
}

func link(name string, status uint32) RDSLicenseServerLink {
	return RDSLicenseServerLink{Name: name, Status: status, StatusName: lsConnectivityName(status), Valid: lsConnectivityValid(status)}
}

func codes(ps []rdsProblem) []string {
	out := []string{}
	for _, p := range ps {
		out = append(out, p.Code)
	}
	return out
}

func TestSessionHostProblems(t *testing.T) {
	tests := []struct {
		name string
		sh   *RDSSessionHost
		want []string
	}{
		{"fresh install", sessionHost(licensingNotConfigured, 14), []string{"mode", "noserver"}},
		{"per user with a usable server", sessionHost(licensingPerUser, 0, link("ls1", lsValidLS)), []string{}},
		{"per device with an old valid server", sessionHost(licensingPerDevice, 0, link("ls1", lsValidWS08R2)), []string{}},
		{"mode set, no server", sessionHost(licensingPerDevice, 50), []string{"noserver"}},
		{"server set, mode not", sessionHost(licensingNotConfigured, 50, link("ls1", lsValidLS)), []string{"mode"}},
		{"one of two servers usable", sessionHost(licensingPerUser, 0, link("ls1", lsNotConnectable), link("ls2", lsValidLS)), []string{}},
		{"no server usable", sessionHost(licensingPerUser, 0, link("LS1", lsNotConnectable), link("ls2", lsAccessDenied)),
			[]string{"server:ls1:6", "server:ls2:8"}},
		{"admin licensing on an app server", sessionHost(licensingRemoteAdmin, 10, link("ls1", lsValidLS)), []string{"mode"}},
		{"AAD per user", sessionHost(licensingAADPerUser, 0, link("ls1", lsValidLS)), []string{}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := codes(sessionHostProblems(tt.sh)); !reflect.DeepEqual(got, tt.want) {
				t.Errorf("problems = %v, want %v", got, tt.want)
			}
		})
	}

	ps := sessionHostProblems(sessionHost(licensingPerUser, 0, link("ls1.corp.local", lsNotInTSCGroup)))
	if len(ps) != 1 || !strings.Contains(ps[0].EN, "license server ls1.corp.local does not let this host request CALs") {
		t.Errorf("unexpected wording: %+v", ps)
	}
}

func TestSessionHostLevel(t *testing.T) {
	problem := []rdsProblem{{Code: "mode"}}
	tests := []struct {
		problems []rdsProblem
		grace    int
		want     int
	}{
		{nil, 0, graceLevelNone},
		{nil, 5, graceLevelNone},
		{problem, 120, graceLevelNone},
		{problem, 30, graceLevelNone},
		{problem, 29, graceLevelEnding},
		{problem, 1, graceLevelEnding},
		{problem, 0, graceLevelEnded},
		{problem, -1, graceLevelEnding},
	}
	for _, tt := range tests {
		if got := sessionHostLevel(tt.problems, tt.grace, 30); got != tt.want {
			t.Errorf("sessionHostLevel(%d problems, grace %d) = %d, want %d", len(tt.problems), tt.grace, got, tt.want)
		}
	}
}

func TestSessionHostAlarmLifecycle(t *testing.T) {
	h := newRDSHarness()

	// Plenty of grace left: shown, not alarmed.
	sh := sessionHost(licensingNotConfigured, 60)
	h.run(&RDSInfo{SessionHost: sh})
	if len(h.alarms.downs(keyRDSSessionHost)) != 0 || sh.Alarm {
		t.Fatalf("alarmed with 60 days of grace left: %+v", h.alarms.calls)
	}
	if len(sh.Problems) != 2 {
		t.Errorf("problems not filled in for the UI: %v", sh.Problems)
	}

	// Within the limit: one alarm and one issue.
	sh = sessionHost(licensingNotConfigured, 14)
	h.run(&RDSInfo{SessionHost: sh})
	downs := h.alarms.downs(keyRDSSessionHost)
	if len(downs) != 1 || downs[0].Force || !sh.Alarm {
		t.Fatalf("want one unforced alarm, got %+v", downs)
	}
	for _, want := range []string{"the licensing mode is not set; no license server is set", "ends in 14 days", "mstsc /admin"} {
		if !strings.Contains(downs[0].Message, want) {
			t.Errorf("alarm %q lacks %q", downs[0].Message, want)
		}
	}
	if got := h.issues.last("down", keyRDSSessionHost).Subject; got != "host1 RDS lisans ek süresi 14 gün içinde bitiyor" {
		t.Errorf("issue subject = %q", got)
	}

	// A day later the problem is the same: no forced repeat.
	h.run(&RDSInfo{SessionHost: sessionHost(licensingNotConfigured, 13)})
	downs = h.alarms.downs(keyRDSSessionHost)
	if len(downs) != 2 || downs[1].Force {
		t.Fatalf("want an unforced repeat, got %+v", downs)
	}

	// The grace period ends: forced at once.
	h.run(&RDSInfo{SessionHost: sessionHost(licensingNotConfigured, 0)})
	downs = h.alarms.downs(keyRDSSessionHost)
	if len(downs) != 3 || !downs[2].Force || !strings.Contains(downs[2].Message, "has ended") {
		t.Fatalf("want a forced 'has ended' alarm, got %+v", downs)
	}

	// Configured: recovered, state forgotten.
	h.run(&RDSInfo{SessionHost: sessionHost(licensingPerUser, 0, link("ls1", lsValidLS))})
	ups := h.alarms.ups(keyRDSSessionHost)
	if len(ups) == 0 || !strings.Contains(ups[len(ups)-1].Message, "works again: Per User mode, license server ls1") {
		t.Fatalf("want a recovery, got %+v", ups)
	}
	if _, ok := h.st["sig:"+keyRDSSessionHost]; ok {
		t.Error("state kept after recovery")
	}
}

func TestSessionHostFailedDeliveryIsRetried(t *testing.T) {
	h := newRDSHarness()
	h.run(&RDSInfo{SessionHost: sessionHost(licensingNotConfigured, 10)})

	h.alarms.deliver = false
	h.run(&RDSInfo{SessionHost: sessionHost(licensingNotConfigured, 0)})
	h.alarms.deliver = true
	h.run(&RDSInfo{SessionHost: sessionHost(licensingNotConfigured, 0)})

	downs := h.alarms.downs(keyRDSSessionHost)
	if len(downs) != 3 || !downs[1].Force || !downs[2].Force {
		t.Fatalf("an undelivered escalation must be forced again: %+v", downs)
	}
	h.run(&RDSInfo{SessionHost: sessionHost(licensingNotConfigured, 0)})
	if downs = h.alarms.downs(keyRDSSessionHost); downs[3].Force {
		t.Errorf("forced again after delivery: %+v", downs)
	}
}

func TestSessionHostReadErrorKeepsAlarms(t *testing.T) {
	h := newRDSHarness()
	sh := sessionHost(licensingPerUser, 0)
	sh.Error = "cannot read the license servers: boom"
	h.run(&RDSInfo{SessionHost: sh})
	if len(h.alarms.downs(keyRDSSessionHost)) != 0 || len(h.alarms.ups(keyRDSSessionHost)) != 0 {
		t.Errorf("a failed read must leave the alarm alone: %+v", h.alarms.calls)
	}
}

func TestRoleRemovedRecovers(t *testing.T) {
	h := newRDSHarness()
	h.run(nil)
	for _, key := range []string{keyRDSSessionHost, keyRDSLicenseServer, keyRDSCALs} {
		if len(h.alarms.ups(key)) != 1 {
			t.Errorf("%s: want a recovery call, got %+v", key, h.alarms.calls)
		}
	}
	if len(h.alarms.downs(keyRDSSessionHost)) != 0 {
		t.Error("alarmed without the role")
	}
}

var builtInPack = CALPack{ID: 2, Type: keyPackBuiltIn, TypeAndModel: "Built-in TS Per Device CAL", ProductVersion: "Windows 2000 Server",
	Total: ^uint32(0), Available: ^uint32(0), Expires: time.Date(2036, 1, 1, 0, 0, 0, 0, time.UTC)}

func activated(b bool) *bool { return &b }

func TestCALGroups(t *testing.T) {
	packs := []CALPack{
		builtInPack,
		{ID: 3, Type: 2, TypeAndModel: "RDS Per User CAL", ProductVersion: "Windows Server 2022", Total: 20, Available: 0, Issued: 20},
		{ID: 4, Type: 1, TypeAndModel: "RDS Per User CAL", ProductVersion: "Windows Server 2022", Total: 30, Available: 5, Issued: 25},
		{ID: 5, Type: 1, TypeAndModel: "RDS Per Device CAL", ProductVersion: "Windows Server 2019", Total: 10, Available: 10},
		{ID: 6, Type: keyPackTemporary, TypeAndModel: "Temporary Licenses for RDS Per Device CAL", ProductVersion: "Windows Server 2019", Total: 3, Issued: 3},
	}
	want := []CALGroup{
		{Kind: "RDS Per Device CAL (Windows Server 2019)", Total: 10, Available: 10},
		{Kind: "RDS Per User CAL (Windows Server 2022)", Total: 50, Available: 5},
	}
	if got := calGroups(packs); !reflect.DeepEqual(got, want) {
		t.Errorf("calGroups =\n%+v\nwant\n%+v", got, want)
	}
}

func TestLicenseServerNotReady(t *testing.T) {
	h := newRDSHarness()
	ls := &RDSLicenseServer{ServiceState: "Running", Activated: activated(false), KeyPacks: []CALPack{builtInPack}}
	h.run(&RDSInfo{LicenseServer: ls})

	if got := ls.Problems; !reflect.DeepEqual(got, []string{
		"it is not activated, so it can only issue temporary licenses",
		"no RDS CALs are installed",
	}) {
		t.Errorf("problems = %v", got)
	}
	downs := h.alarms.downs(keyRDSLicenseServer)
	if len(downs) != 1 || !strings.HasPrefix(downs[0].Message, "The RD license server on this host cannot issue RDS CALs: it is not activated") {
		t.Fatalf("unexpected alarms: %+v", downs)
	}
	if len(h.alarms.downs(keyRDSCALs)) != 0 {
		t.Error("CAL alarm without CALs")
	}

	// Activated and CALs installed: recovered.
	ls = &RDSLicenseServer{ServiceState: "Running", Activated: activated(true), KeyPacks: []CALPack{builtInPack,
		{ID: 3, Type: 2, TypeAndModel: "RDS Per User CAL", ProductVersion: "Windows Server 2025", Total: 25, Available: 25,
			Expires: time.Date(2038, 1, 19, 0, 0, 0, 0, time.UTC)}}}
	h.run(&RDSInfo{LicenseServer: ls})
	if ups := h.alarms.ups(keyRDSLicenseServer); len(ups) != 1 || !strings.Contains(ups[0].Message, "can issue RDS CALs again") {
		t.Errorf("want a recovery, got %+v", ups)
	}
	if len(ls.Problems) != 0 || len(ls.CALProblems) != 0 {
		t.Errorf("unexpected problems: %v %v", ls.Problems, ls.CALProblems)
	}
}

func TestLicenseServerServiceStopped(t *testing.T) {
	h := newRDSHarness()
	ls := &RDSLicenseServer{ServiceState: "Stopped"}
	h.run(&RDSInfo{LicenseServer: ls})
	downs := h.alarms.downs(keyRDSLicenseServer)
	if len(downs) != 1 || !strings.Contains(downs[0].Message, "TermServLicensing) is Stopped") {
		t.Fatalf("unexpected alarms: %+v", downs)
	}
	if len(h.alarms.ups(keyRDSCALs)) != 0 {
		t.Error("a stopped service must not recover the CAL alarm")
	}
}

func TestCALProblems(t *testing.T) {
	first := testNow.Add(40 * 24 * time.Hour)
	ls := &RDSLicenseServer{
		ServiceState: "Running",
		Activated:    activated(true),
		KeyPacks: []CALPack{
			builtInPack,
			{ID: 3, Type: 2, TypeAndModel: "RDS Per User CAL", ProductVersion: "Windows Server 2022", Total: 50, Available: 0, Issued: 50,
				Expires: time.Date(2038, 1, 19, 0, 0, 0, 0, time.UTC)},
			{ID: 4, Type: 2, TypeAndModel: "RDS Per Device CAL", ProductVersion: "Windows Server 2022", Total: 10, Available: 4,
				Expires: testNow.Add(10*24*time.Hour + time.Hour)},
			{ID: 5, Type: 2, TypeAndModel: "RDS Per Device CAL", ProductVersion: "Windows Server 2019", Total: 5, Available: 5,
				Expires: testNow.Add(-time.Hour)},
		},
		TemporaryLicenses:    3,
		FirstTemporaryExpiry: &first,
	}
	ps := calProblems(ls, 30, testNow)
	if got, want := codes(ps), []string{"used:RDS Per User CAL (Windows Server 2022)", "expiring:4", "expired:5", "temporary"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("codes = %v, want %v", got, want)
	}
	for i, want := range []string{
		"all 50 RDS Per User CAL (Windows Server 2022) are issued",
		"CAL pack 4 (10 RDS Per Device CAL (Windows Server 2022)) expires in 10 days, on 2027-01-04",
		"CAL pack 5 (5 RDS Per Device CAL (Windows Server 2019)) expired on 2026-12-25",
		"3 clients hold temporary licenses because no CAL could be issued to them; the first expires in 40 days, on 2027-02-03, and that client is then refused",
	} {
		if ps[i].EN != want {
			t.Errorf("problem %d = %q, want %q", i, ps[i].EN, want)
		}
	}

	// One alarm for all of them; a new problem forces a new one.
	h := newRDSHarness()
	h.run(&RDSInfo{LicenseServer: ls})
	ls.TemporaryLicenses, ls.FirstTemporaryExpiry = 0, nil
	h.run(&RDSInfo{LicenseServer: ls})
	downs := h.alarms.downs(keyRDSCALs)
	if len(downs) != 2 || downs[0].Force || !downs[1].Force {
		t.Fatalf("want an alarm and a forced update, got %+v", downs)
	}
	if got := h.issues.last("down", keyRDSCALs).Body; !strings.HasPrefix(got, "Bu sunucudaki RD lisans sunucusunun RDS CAL lisansları:\n- 50 adet") {
		t.Errorf("unexpected issue body: %q", got)
	}
}

func TestRDSRender(t *testing.T) {
	info := &RDSInfo{
		SessionHost:   sessionHost(licensingNotConfigured, 14),
		LicenseServer: &RDSLicenseServer{ServiceState: "Running", Activated: activated(false), KeyPacks: []CALPack{builtInPack}},
	}
	newRDSHarness().run(info)
	out := info.render()
	for _, want := range []string{
		"RDS Licensing (Session Host)", "Licensing mode", "Not Configured", "License servers", "none set",
		"Grace period", "14 days left",
		"RDS Licensing (License Server)", "TermServLicensing", "not activated", "none installed",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("render lacks %q:\n%s", want, out)
		}
	}
}
