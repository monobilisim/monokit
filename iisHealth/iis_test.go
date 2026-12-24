package iisHealth

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"errors"
	"math/big"
	"net"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"
	"unicode/utf16"
)

// Trimmed output of appcmd on Windows Server 2025, with the names WAS and
// appcmd were seen to handle: spaces and Turkish letters.
const siteXML = `<?xml version="1.0" encoding="UTF-8"?>
<appcmd>
    <SITE SITE.NAME="Default Web Site" SITE.ID="1" bindings="http/*:80:" state="Started">
        <site name="Default Web Site" id="1" serverAutoStart="true">
            <bindings>
                <binding protocol="http" bindingInformation="*:80:" sslFlags="0" />
            </bindings>
            <ftpServer><security><ssl /></security></ftpServer>
        </site>
    </SITE>
    <SITE SITE.NAME="Site-Çağrı" SITE.ID="7" bindings="https/*:8444:sni.test.local" state="Stopped">
        <site name="Site-Çağrı" id="7" serverAutoStart="false">
            <bindings>
                <binding protocol="https" bindingInformation="*:8444:sni.test.local" sslFlags="1" />
                <binding protocol="net.tcp" bindingInformation="808:*" sslFlags="0" />
            </bindings>
        </site>
    </SITE>
</appcmd>`

const poolXML = `<?xml version="1.0" encoding="UTF-8"?>
<appcmd>
    <APPPOOL APPPOOL.NAME="DefaultAppPool" PipelineMode="Integrated" RuntimeVersion="v4.0" state="Started">
        <add name="DefaultAppPool" autoStart="true" startMode="OnDemand"><processModel /></add>
    </APPPOOL>
    <APPPOOL APPPOOL.NAME="Havuz-ŞğüİçÖ" PipelineMode="Classic" RuntimeVersion="" state="Stopped">
        <add name="Havuz-ŞğüİçÖ" autoStart="false" />
    </APPPOOL>
    <APPPOOL APPPOOL.NAME="NoConfig" PipelineMode="Integrated" RuntimeVersion="v4.0" state="Stopped" />
</appcmd>`

const appXML = `<?xml version="1.0" encoding="UTF-8"?>
<appcmd>
    <APP path="/" APP.NAME="Default Web Site/" APPPOOL.NAME="DefaultAppPool" SITE.NAME="Default Web Site" />
    <APP path="/api" APP.NAME="Default Web Site/api" APPPOOL.NAME="havuz-şğüiçö" SITE.NAME="Default Web Site" />
    <APP path="/" APP.NAME="Site-Çağrı/" APPPOOL.NAME="Havuz-ŞğüİçÖ" SITE.NAME="Site-Çağrı" />
</appcmd>`

func TestParseSites(t *testing.T) {
	sites, err := parseSites([]byte(siteXML))
	if err != nil {
		t.Fatal(err)
	}
	want := []Site{
		{Name: "Default Web Site", ID: "1", State: "Started", ServerAutoStart: true,
			Bindings: []Binding{{Protocol: "http", Information: "*:80:"}}},
		{Name: "Site-Çağrı", ID: "7", State: "Stopped", ServerAutoStart: false,
			Bindings: []Binding{
				{Protocol: "https", Information: "*:8444:sni.test.local", SslFlags: 1},
				{Protocol: "net.tcp", Information: "808:*"},
			}},
	}
	if !reflect.DeepEqual(sites, want) {
		t.Errorf("parseSites =\n%+v\nwant\n%+v", sites, want)
	}

	empty, err := parseSites([]byte(`<?xml version="1.0" encoding="UTF-8"?><appcmd></appcmd>`))
	if err != nil || empty == nil || len(empty) != 0 {
		t.Errorf("parseSites(empty) = %#v, %v; want an empty, non-nil list", empty, err)
	}
}

func TestParseAppPoolsAndApps(t *testing.T) {
	pools, err := parseAppPools([]byte(poolXML))
	if err != nil {
		t.Fatal(err)
	}
	if len(pools) != 3 {
		t.Fatalf("got %d pools, want 3", len(pools))
	}
	if !pools[0].AutoStart || pools[1].AutoStart || !pools[2].AutoStart {
		t.Errorf("autoStart = %v %v %v, want true false true (missing means the default, true)",
			pools[0].AutoStart, pools[1].AutoStart, pools[2].AutoStart)
	}
	if pools[1].Name != "Havuz-ŞğüİçÖ" || pools[1].State != "Stopped" || pools[1].Pipeline != "Classic" {
		t.Errorf("pool 1 = %+v", pools[1])
	}

	apps, err := parseApps([]byte(appXML))
	if err != nil {
		t.Fatal(err)
	}
	// Pool names match without case, as in IIS.
	if got, want := apps[strings.ToLower("Havuz-ŞğüİçÖ")], []string{"Default Web Site/api", "Site-Çağrı/"}; !reflect.DeepEqual(got, want) {
		t.Errorf("apps of Havuz = %v, want %v", got, want)
	}
}

func TestRunAppcmdUsesOutputNotExitCode(t *testing.T) {
	orig := commandRunner
	defer func() { commandRunner = orig }()

	// appcmd exits with 1 when a list is empty.
	commandRunner = func(string, ...string) ([]byte, error) {
		return []byte(`<?xml version="1.0" encoding="UTF-8"?><appcmd></appcmd>`), &exitError{}
	}
	if _, err := runAppcmd("list", "site", "/xml"); err != nil {
		t.Errorf("empty list: %v", err)
	}

	commandRunner = func(string, ...string) ([]byte, error) {
		return []byte("ERROR ( message:Configuration error \nFilename: applicationHost.config )"), &exitError{}
	}
	if _, err := runAppcmd("list", "site"); err == nil || !strings.Contains(err.Error(), "Configuration error") {
		t.Errorf("appcmd error = %v, want its message", err)
	}
}

type exitError struct{}

func (*exitError) Error() string { return "exit status 1" }

func TestSplitBinding(t *testing.T) {
	tests := []struct {
		info           string
		ip, port, host string
		ok             bool
	}{
		{"*:80:", "*", "80", "", true},
		{"*:443:www.example.com", "*", "443", "www.example.com", true},
		{"10.0.0.5:443:", "10.0.0.5", "443", "", true},
		{"[::1]:8443:host", "[::1]", "8443", "host", true},
		{"808:*", "", "", "", false}, // net.tcp
		{"localhost", "", "", "", false},
		{"*:x:", "", "", "", false},
	}
	for _, tt := range tests {
		ip, port, host, ok := splitBinding(tt.info)
		if ip != tt.ip || port != tt.port || host != tt.host || ok != tt.ok {
			t.Errorf("splitBinding(%q) = %q %q %q %v, want %q %q %q %v",
				tt.info, ip, port, host, ok, tt.ip, tt.port, tt.host, tt.ok)
		}
	}
}

func TestCertTargets(t *testing.T) {
	sites := []Site{
		{Name: "a", Bindings: []Binding{
			{Protocol: "http", Information: "*:80:"},
			{Protocol: "https", Information: "*:443:"},
			{Protocol: "HTTPS", Information: "*:443:www.example.com"},
			{Protocol: "https", Information: "*:443:*.example.com"},
		}},
		{Name: "b", Bindings: []Binding{
			{Protocol: "https", Information: "10.0.0.5:8443:"},
			{Protocol: "https", Information: "[::1]:9443:v6.example.com"},
		}},
	}
	got := certTargets(sites)
	// "*:443:" and "*:443:*.example.com" both connect to 127.0.0.1:443
	// without SNI (a wildcard is no host name), so they are one check.
	want := []certTarget{
		{Endpoint: "https://*:443", Address: "127.0.0.1:443", Sites: []string{"a"}},
		{Endpoint: "https://10.0.0.5:8443", Address: "10.0.0.5:8443", Sites: []string{"b"}},
		{Endpoint: "https://v6.example.com:9443", Address: "[::1]:9443", ServerName: "v6.example.com", Sites: []string{"b"}},
		{Endpoint: "https://www.example.com:443", Address: "127.0.0.1:443", ServerName: "www.example.com", Sites: []string{"a"}},
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("certTargets =\n%+v\nwant\n%+v", got, want)
	}
}

func utf16LE(s string) []byte {
	u := utf16.Encode([]rune(s))
	b := []byte{0xff, 0xfe}
	for _, c := range u {
		b = append(b, byte(c), byte(c>>8))
	}
	return b
}

// Two WAS events as wevtutil /f:RenderedXml /uni:true prints them: back to
// back, newest first, in UTF-16 with a byte order mark.
const wasEventsXML = `<Event xmlns='http://schemas.microsoft.com/win/2004/08/events/event'><System><Provider Name='Microsoft-Windows-WAS'/><EventID Qualifiers='32768'>5057</EventID><TimeCreated SystemTime='2026-12-24T07:45:21.2120871Z'/></System><EventData><Data Name='AppPoolID'>Havuz-ŞğüİçÖ</Data><Binary></Binary></EventData><RenderingInfo Culture='tr-TR'><Message>Application pool Havuz-ŞğüİçÖ has been disabled.   WAS did not create a worker process.</Message></RenderingInfo></Event><Event xmlns='http://schemas.microsoft.com/win/2004/08/events/event'><System><Provider Name='Microsoft-Windows-WAS'/><EventID Qualifiers='32768'>5021</EventID><TimeCreated SystemTime='2026-12-24T07:45:21.2119194Z'/></System><EventData><Data Name='AppPoolID'>Havuz-ŞğüİçÖ</Data><Binary>2E050780</Binary></EventData><RenderingInfo Culture='tr-TR'><Message>The identity of application pool Havuz-ŞğüİçÖ is invalid.</Message></RenderingInfo></Event><Event xmlns='http://schemas.microsoft.com/win/2004/08/events/event'><System><Provider Name='Microsoft-Windows-WAS'/><EventID>5211</EventID><TimeCreated SystemTime='2026-12-24T07:44:03Z'/></System><EventData><Data Name='Mode'>Classic</Data></EventData><RenderingInfo><Message>WAS started.</Message></RenderingInfo></Event>`

func TestParseWASEvents(t *testing.T) {
	events, err := parseWASEvents(decodeUTF16(utf16LE(wasEventsXML)))
	if err != nil {
		t.Fatal(err)
	}
	if len(events) != 1 {
		t.Fatalf("got %d pools, want 1: %+v", len(events), events)
	}
	ev, ok := events[strings.ToLower("Havuz-ŞğüİçÖ")]
	if !ok {
		t.Fatalf("no event for the pool: %+v", events)
	}
	if ev.ID != 5057 || ev.Message != "Application pool Havuz-ŞğüİçÖ has been disabled. WAS did not create a worker process." {
		t.Errorf("newest event = %+v", ev)
	}
	if want := time.Date(2026, 12, 24, 7, 45, 21, 212087100, time.UTC); !ev.Time.Equal(want) {
		t.Errorf("time = %v, want %v", ev.Time, want)
	}

	if got := decodeUTF16([]byte("<Event/>")); string(got) != "<Event/>" {
		t.Errorf("decodeUTF16 changed UTF-8 input: %q", got)
	}
}

func TestMarkPoolsAndSites(t *testing.T) {
	cfg := Config{ExcludeAppPools: []string{"legacy-*"}, ExcludeSites: []string{"OLD SITE"}}
	pools := []AppPool{
		{Name: "running", State: "Started", AutoStart: true, Apps: []string{"a/"}},
		{Name: "starting", State: "Starting", AutoStart: true, Apps: []string{"a/"}},
		{Name: "crashed", State: "Stopped", AutoStart: true, Apps: []string{"a/"}},
		{Name: "unused", State: "Stopped", AutoStart: true},
		{Name: "off", State: "Stopped", AutoStart: false, Apps: []string{"a/"}},
		{Name: "Legacy-1", State: "Stopped", AutoStart: true, Apps: []string{"a/"}},
	}
	markPools(pools, cfg)
	for _, p := range pools {
		if want := p.Name == "crashed"; p.Alarm != want {
			t.Errorf("pool %s: alarm = %v, want %v", p.Name, p.Alarm, want)
		}
	}
	if !pools[5].Excluded {
		t.Errorf("Legacy-1 should match legacy-*")
	}

	sites := []Site{
		{Name: "up", State: "Started", ServerAutoStart: true},
		{Name: "down", State: "Stopped", ServerAutoStart: true},
		{Name: "off", State: "Stopped", ServerAutoStart: false},
		{Name: "Old Site", State: "Stopped", ServerAutoStart: true},
	}
	markSites(sites, cfg)
	for _, s := range sites {
		if want := s.Name == "down"; s.Alarm != want {
			t.Errorf("site %s: alarm = %v, want %v", s.Name, s.Alarm, want)
		}
	}
}

// fakeAlarms records alarms. Like the real ones, an alarm is active once
// delivered, and only then does an up alarm go out.
type fakeAlarms struct {
	sent     []string
	locked   map[string]bool
	undelivr bool
}

func newFakeAlarms() *fakeAlarms { return &fakeAlarms{locked: map[string]bool{}} }

func (f *fakeAlarms) Down(service, message string, force bool) {
	if f.locked[service] && !force {
		return
	}
	if f.undelivr {
		return
	}
	f.locked[service] = true
	f.sent = append(f.sent, "DOWN "+service+": "+message)
}

func (f *fakeAlarms) Up(service, message string) {
	if !f.locked[service] {
		return
	}
	delete(f.locked, service)
	f.sent = append(f.sent, "UP "+service+": "+message)
}

func (f *fakeAlarms) Locked(service string) bool { return f.locked[service] }

func (f *fakeAlarms) take() []string {
	s := f.sent
	f.sent = nil
	return s
}

type memStore map[string]string

func (m memStore) Get(key string) (string, bool) { v, ok := m[key]; return v, ok }
func (m memStore) Put(key, value string)         { m[key] = value }
func (m memStore) Delete(key string)             { delete(m, key) }

func TestEvaluateServices(t *testing.T) {
	a := newFakeAlarms()
	svc := func(w3svcState, w3svcStart, wasState string) []ServiceInfo {
		return []ServiceInfo{
			{Name: "W3SVC", DisplayName: "World Wide Web Publishing Service", Installed: true, State: w3svcState, StartType: w3svcStart},
			{Name: "WAS", DisplayName: "Windows Process Activation Service", Installed: true, State: wasState, StartType: "Manual"},
		}
	}

	if w, was := evaluateServices(svc("Running", "Automatic", "Running"), a); !w || !was || len(a.take()) != 0 {
		t.Fatalf("running IIS should not alarm")
	}

	w, was := evaluateServices(svc("Stopped", "Automatic", "Stopped"), a)
	sent := a.take()
	if w || was || len(sent) != 1 || !strings.Contains(sent[0], "W3SVC (World Wide Web Publishing Service) is Stopped; WAS") {
		t.Fatalf("stopped IIS: %v %v %v", w, was, sent)
	}

	// A disabled W3SVC means IIS is meant to be off: the alarm recovers.
	evaluateServices(svc("Stopped", "Disabled", "Stopped"), a)
	if sent := a.take(); len(sent) != 1 || !strings.HasPrefix(sent[0], "UP iisHealth_service") {
		t.Fatalf("disabled W3SVC: %v", sent)
	}
}

func TestEvaluatePoolsAndSites(t *testing.T) {
	a := newFakeAlarms()
	pool := AppPool{Name: "PoolCrash", State: "Stopped", AutoStart: true, Apps: []string{"SiteCrash/"}, Alarm: true,
		LastEvent: &Event{ID: 5057, Time: time.Date(2026, 12, 24, 7, 45, 0, 0, time.UTC), Message: "Application pool PoolCrash has been disabled."}}
	evaluatePools([]AppPool{pool}, a)
	sent := a.take()
	if len(sent) != 1 || !strings.Contains(sent[0], "IIS application pool PoolCrash is Stopped") ||
		!strings.Contains(sent[0], "SiteCrash/") || !strings.Contains(sent[0], "Last WAS event (5057") {
		t.Fatalf("pool down: %v", sent)
	}

	// Still down: no repeat.
	evaluatePools([]AppPool{pool}, a)
	if sent := a.take(); len(sent) != 0 {
		t.Fatalf("repeat: %v", sent)
	}

	pool.State, pool.Alarm = "Started", false
	evaluatePools([]AppPool{pool}, a)
	if sent := a.take(); len(sent) != 1 || !strings.Contains(sent[0], "UP iisHealth_apppool_PoolCrash: IIS application pool PoolCrash is Started again.") {
		t.Fatalf("pool up: %v", sent)
	}

	site := Site{Name: "Shop", State: "Stopped", ServerAutoStart: true, Alarm: true,
		Bindings: []Binding{{Protocol: "https", Information: "*:443:shop.example.com"}}}
	evaluateSites([]Site{site}, a)
	if sent := a.take(); len(sent) != 1 || !strings.Contains(sent[0], "IIS site Shop is Stopped (bindings: https/*:443:shop.example.com).") {
		t.Fatalf("site down: %v", sent)
	}
	site.Excluded, site.Alarm = true, false
	evaluateSites([]Site{site}, a)
	if sent := a.take(); len(sent) != 1 || !strings.Contains(sent[0], "excluded in iis.yml") {
		t.Fatalf("site excluded: %v", sent)
	}
}

func certAt(endpoint string, status string, days int) CertInfo {
	notAfter := time.Date(2027, 1, 1, 0, 0, 0, 0, time.UTC)
	return CertInfo{Endpoint: endpoint, Address: "127.0.0.1:443", Sites: []string{"Shop"}, Status: status,
		NotAfter: &notAfter, DaysLeft: &days, Subject: "CN=shop", Issuer: "CN=ca"}
}

func TestEvaluateCertsLevels(t *testing.T) {
	a := newFakeAlarms()
	st := memStore{}
	ep := "https://shop.example.com:443"
	run := func(c CertInfo) []string {
		evaluateCerts([]CertInfo{c}, 14, st, a)
		return a.take()
	}

	if sent := run(certAt(ep, CertValid, 90)); len(sent) != 0 {
		t.Fatalf("valid: %v", sent)
	}
	sent := run(certAt(ep, CertExpiring, 10))
	if len(sent) != 1 || !strings.Contains(sent[0], "DOWN iisHealth_cert_shop.example.com:443: The TLS certificate of "+ep+" (site Shop) expires in 10 days") {
		t.Fatalf("expiring: %v", sent)
	}
	if sent := run(certAt(ep, CertExpiring, 9)); len(sent) != 0 {
		t.Fatalf("still expiring must not repeat: %v", sent)
	}
	if sent := run(certAt(ep, CertExpired, -1)); len(sent) != 1 || !strings.Contains(sent[0], "has expired on 2027-01-01 00:00 UTC") {
		t.Fatalf("expired: %v", sent)
	}
	if sent := run(certAt(ep, CertExpiring, 5)); len(sent) != 1 || !strings.Contains(sent[0], "was replaced, but the new one also expires in 5 days") {
		t.Fatalf("replaced by an expiring one: %v", sent)
	}
	if sent := run(certAt(ep, CertValid, 80)); len(sent) != 1 || !strings.Contains(sent[0], "UP iisHealth_cert_shop.example.com:443: The TLS certificate of "+ep+" (site Shop) was renewed: it expires in 80 days") {
		t.Fatalf("renewed: %v", sent)
	}
	if _, ok := st[certLevelState+ep]; ok {
		t.Errorf("level state kept after renewal")
	}
}

func TestEvaluateCertsErrorsAndRetries(t *testing.T) {
	a := newFakeAlarms()
	st := memStore{}
	ep := "https://*:8445"

	broken := CertInfo{Endpoint: ep, Address: "127.0.0.1:8445", Sites: []string{"NoCert"}, Status: CertError, Problem: "remote error: tls: handshake failure"}
	evaluateCerts([]CertInfo{broken}, 14, st, a)
	if sent := a.take(); len(sent) != 1 || !strings.Contains(sent[0], "DOWN iisHealth_certcheck_*:8445: Cannot read the TLS certificate of https://*:8445 (site NoCert, connecting to 127.0.0.1:8445): remote error") {
		t.Fatalf("unreadable: %v", sent)
	}

	// An expiry alarm that could not be delivered is tried again.
	a.undelivr = true
	evaluateCerts([]CertInfo{certAt(ep, CertExpiring, 3)}, 14, st, a)
	if sent := a.take(); len(sent) != 1 || !strings.HasPrefix(sent[0], "UP iisHealth_certcheck_*:8445: The TLS certificate of https://*:8445 can be read again.") {
		t.Fatalf("readable again: %v", sent)
	}
	if _, ok := st[certLevelState+ep]; ok {
		t.Fatalf("level saved although the alarm was not delivered")
	}
	a.undelivr = false
	evaluateCerts([]CertInfo{certAt(ep, CertExpiring, 3)}, 14, st, a)
	if sent := a.take(); len(sent) != 1 || !strings.HasPrefix(sent[0], "DOWN iisHealth_cert_*:8445") {
		t.Fatalf("retry: %v", sent)
	}
}

func TestCloseRemoved(t *testing.T) {
	a := newFakeAlarms()
	st := memStore{}
	a.locked[poolKey("gone")] = true
	a.locked[siteKey("old")] = true
	a.locked[certKey("https://old.example.com:443")] = true
	st[certLevelState+"https://old.example.com:443"] = "1"

	closeRemoved(
		[]AppPool{{Name: "gone"}, {Name: "kept"}},
		[]Site{{Name: "old"}},
		[]CertInfo{{Endpoint: "https://old.example.com:443"}},
		st, a)
	if sent := a.take(); len(sent) != 0 {
		t.Fatalf("first run: %v", sent)
	}

	// Pools were not checked this run (nil): what was seen is kept.
	closeRemoved(nil, []Site{}, []CertInfo{}, st, a)
	sent := a.take()
	want := []string{
		"UP iisHealth_site_old: IIS site old was removed.",
		"UP iisHealth_cert_old.example.com:443: The TLS certificate of https://old.example.com:443 is no longer checked: its binding was removed, or its site stopped or was excluded.",
	}
	if !reflect.DeepEqual(sent, want) {
		t.Fatalf("removed =\n%q\nwant\n%q", sent, want)
	}
	if _, ok := st[certLevelState+"https://old.example.com:443"]; ok {
		t.Errorf("level state of a removed certificate kept")
	}

	closeRemoved([]AppPool{{Name: "kept"}}, nil, nil, st, a)
	if sent := a.take(); len(sent) != 1 || sent[0] != "UP iisHealth_apppool_gone: IIS application pool gone was removed." {
		t.Fatalf("pool removed: %v", sent)
	}
}

func TestLoadConfig(t *testing.T) {
	cfg, err := loadConfig(t.TempDir())
	if err != nil || cfg.CertExpiryDays != 14 || cfg.CertTimeoutSeconds != 5 || !cfg.certificatesEnabled() {
		t.Fatalf("no iis.yml: %+v, %v", cfg, err)
	}

	dir := t.TempDir()
	write := func(body string) {
		if err := os.WriteFile(filepath.Join(dir, "iis.yml"), []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	write("cert_expiry_days: 30\ncheck_certificates: false\nexclude_app_pools: [\"a\", \"b-*\"]\nexclude_sites: [old]\n")
	cfg, err = loadConfig(dir)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.CertExpiryDays != 30 || cfg.CertTimeoutSeconds != 5 || cfg.certificatesEnabled() ||
		!reflect.DeepEqual(cfg.ExcludeAppPools, []string{"a", "b-*"}) || !reflect.DeepEqual(cfg.ExcludeSites, []string{"old"}) {
		t.Errorf("iis.yml: %+v", cfg)
	}

	write("cert_expiry_days: [oops\n")
	cfg, err = loadConfig(dir)
	if err == nil || cfg.CertExpiryDays != 14 {
		t.Errorf("broken iis.yml: %+v, %v; want the defaults and an error", cfg, err)
	}
}

func TestMatchesAny(t *testing.T) {
	for _, tt := range []struct {
		name     string
		patterns []string
		want     bool
	}{
		{"Classic .NET AppPool", []string{"classic .net apppool"}, true},
		{"old-shop", []string{"OLD-*"}, true},
		{"shop", []string{"old-*", " "}, false},
		{"Site[1]", []string{"Site[1]"}, true}, // not a valid wildcard, but equal
	} {
		if got := matchesAny(tt.name, tt.patterns); got != tt.want {
			t.Errorf("matchesAny(%q, %q) = %v, want %v", tt.name, tt.patterns, got, tt.want)
		}
	}
}

func selfSigned(t *testing.T, name string, notAfter time.Time) tls.Certificate {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	tmpl := &x509.Certificate{
		SerialNumber: big.NewInt(time.Now().UnixNano()),
		Subject:      pkix.Name{CommonName: name},
		DNSNames:     []string{name},
		NotBefore:    time.Now().Add(-time.Hour),
		NotAfter:     notAfter,
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	return tls.Certificate{Certificate: [][]byte{der}, PrivateKey: key}
}

// tlsServer serves one certificate per SNI name; "" is the certificate for
// clients that send none.
func tlsServer(t *testing.T, certs map[string]tls.Certificate) string {
	t.Helper()
	ln, err := tls.Listen("tcp", "127.0.0.1:0", &tls.Config{
		GetCertificate: func(hello *tls.ClientHelloInfo) (*tls.Certificate, error) {
			c, ok := certs[hello.ServerName]
			if !ok {
				c = certs[""]
			}
			return &c, nil
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ln.Close() })
	go func() {
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			go func(c net.Conn) {
				_ = c.(*tls.Conn).Handshake()
				c.Close()
			}(conn)
		}
	}()
	return ln.Addr().String()
}

func TestCheckCertificates(t *testing.T) {
	now := time.Now()
	addr := tlsServer(t, map[string]tls.Certificate{
		"":               selfSigned(t, "default.test", now.Add(400*24*time.Hour+time.Hour)),
		"sni.test.local": selfSigned(t, "sni.test.local", now.Add(5*24*time.Hour+time.Hour)),
		"old.test.local": selfSigned(t, "old.test.local", now.Add(-time.Hour)),
	})

	// Nothing listens on this one.
	closed, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	closedAddr := closed.Addr().String()
	closed.Close()

	targets := []certTarget{
		{Endpoint: "https://*:1", Address: addr, Sites: []string{"a"}},
		{Endpoint: "https://sni.test.local:1", Address: addr, ServerName: "sni.test.local", Sites: []string{"b"}},
		{Endpoint: "https://old.test.local:1", Address: addr, ServerName: "old.test.local", Sites: []string{"c"}},
		{Endpoint: "https://*:2", Address: closedAddr, Sites: []string{"d"}},
	}
	got := checkCertificates(targets, 14, 2*time.Second, now)

	if got[0].Status != CertValid || *got[0].DaysLeft != 400 || got[0].Subject != "CN=default.test" {
		t.Errorf("default certificate: %+v", got[0])
	}
	if got[1].Status != CertExpiring || *got[1].DaysLeft != 5 || got[1].Subject != "CN=sni.test.local" {
		t.Errorf("SNI certificate: %+v", got[1])
	}
	if got[2].Status != CertExpired {
		t.Errorf("expired certificate: %+v", got[2])
	}
	if got[3].Status != CertError || got[3].Problem == "" {
		t.Errorf("closed port: %+v", got[3])
	}
}

func TestDescribeTLSError(t *testing.T) {
	reset := &net.OpError{Op: "read", Net: "tcp",
		Source: &net.TCPAddr{IP: net.IPv4(127, 0, 0, 1), Port: 56766},
		Addr:   &net.TCPAddr{IP: net.IPv4(127, 0, 0, 1), Port: 8445},
		Err:    errors.New("wsarecv: An existing connection was forcibly closed by the remote host.")}
	got := describeTLSError(reset)
	if strings.Contains(got, "56766") || !strings.HasPrefix(got, "read: wsarecv: An existing connection was forcibly closed") ||
		!strings.Contains(got, "netsh http show sslcert") {
		t.Errorf("describeTLSError(reset) = %q", got)
	}
	if got := describeTLSError(errors.New("tls: handshake failure")); got != "tls: handshake failure" {
		t.Errorf("describeTLSError(other) = %q", got)
	}
}
