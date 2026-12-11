package entraHealth

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"sort"
	"strings"
	"time"

	"github.com/spf13/viper"
)

const (
	configName = "entra"

	defaultLoginURL             = "https://login.microsoftonline.com"
	defaultGraphURL             = "https://graph.microsoft.com"
	defaultTimeoutSeconds       = 15
	defaultCheckIntervalMinutes = 60
)

// defaultNotifyDays alarms once a week through the last four weeks before a
// secret expires, the cadence used for domain expiry in Uptime Kuma.
var defaultNotifyDays = []int{28, 21, 14, 7}

// Config mirrors entra.yml. It is read with its own viper instance, so keys
// from global.yml or another component's config cannot shadow it.
type Config struct {
	// NotifyDays lists the days-left marks at which an alarm is sent; each
	// mark alarms once.
	NotifyDays []int `mapstructure:"notify_days"`
	// CheckIntervalMinutes is how long a successful check is reused before
	// Microsoft is asked again. Every check is a sign-in of the app, so it is
	// not repeated on every daemon run.
	CheckIntervalMinutes *int  `mapstructure:"check_interval_minutes"`
	TimeoutSeconds       int   `mapstructure:"timeout_seconds"`
	Apps                 []App `mapstructure:"apps"`
}

// App is one OAuth client whose secret is watched.
type App struct {
	Name         string `mapstructure:"name"`
	TenantID     string `mapstructure:"tenant_id"`
	ClientID     string `mapstructure:"client_id"`
	ClientSecret string `mapstructure:"client_secret"`
	// Scope defaults to <graph_url>/.default. Any scope the app may request
	// will do: the token request only proves the secret is accepted.
	Scope string `mapstructure:"scope"`
	// Resource is sent for AD FS servers that expect the v1 parameter.
	Resource string `mapstructure:"resource"`
	// TokenURL replaces the Entra ID endpoint, for on-prem AD FS or a
	// sovereign cloud.
	TokenURL string `mapstructure:"token_url"`
	// GraphURL is where the secret's expiry is read. It defaults to Microsoft
	// Graph only when TokenURL is not set.
	GraphURL string `mapstructure:"graph_url"`
	// ExpiresAt gives the expiry by hand, for apps that cannot read their own
	// registration from Graph. When set, Graph is not asked.
	// It is untyped because YAML turns an unquoted date into a timestamp.
	ExpiresAt any `mapstructure:"expires_at"`
}

// target is an App resolved to the values a check uses. A target with Err set
// is reported but not checked.
type target struct {
	Name      string
	ClientID  string
	TokenURL  string
	GraphURL  string // empty: the expiry is not read from Graph
	Scope     string
	Resource  string
	ExpiresAt *time.Time
	Err       string

	secret string
}

// fingerprint changes whenever anything that affects a check's outcome does,
// so a cached result is never reused after the config is edited.
func (t target) fingerprint() string {
	expires := ""
	if t.ExpiresAt != nil {
		expires = t.ExpiresAt.UTC().Format(time.RFC3339)
	}
	h := sha256.New()
	for _, s := range []string{t.ClientID, t.secret, t.TokenURL, t.GraphURL, t.Scope, t.Resource, expires, t.Err} {
		h.Write([]byte(s))
		h.Write([]byte{0})
	}
	return hex.EncodeToString(h.Sum(nil))
}

func configDirs() []string {
	if runtime.GOOS != "windows" {
		return []string{"/etc/mono"}
	}
	var dirs []string
	if exePath, err := os.Executable(); err == nil {
		dirs = append(dirs, filepath.Join(filepath.Dir(exePath), "config"), filepath.Dir(exePath))
	}
	return append(dirs, `C:\ProgramData\mono`)
}

func loadConfig(dirs ...string) (Config, error) {
	v := viper.New()
	v.SetConfigName(configName)
	v.SetConfigType("yaml")
	for _, d := range dirs {
		v.AddConfigPath(d)
	}
	if err := v.ReadInConfig(); err != nil {
		return Config{}, fmt.Errorf("read %s config: %w", configName, err)
	}

	var cfg Config
	if err := v.Unmarshal(&cfg); err != nil {
		return Config{}, fmt.Errorf("parse %s config: %w", configName, err)
	}
	for i := range cfg.Apps {
		a := &cfg.Apps[i]
		a.TenantID = expandEnvRef(a.TenantID)
		a.ClientID = expandEnvRef(a.ClientID)
		a.ClientSecret = expandEnvRef(a.ClientSecret)
	}
	applyDefaults(&cfg)
	return cfg, nil
}

var envRefPattern = regexp.MustCompile(`^\$\{([A-Za-z_][A-Za-z0-9_]*)\}$`)

// expandEnvRef replaces a value that is exactly ${NAME} with that environment
// variable. Anything else is kept as written: a secret may contain '$'.
func expandEnvRef(s string) string {
	s = strings.TrimSpace(s)
	if m := envRefPattern.FindStringSubmatch(s); m != nil {
		return os.Getenv(m[1])
	}
	return s
}

func applyDefaults(cfg *Config) {
	cfg.NotifyDays = normalizeNotifyDays(cfg.NotifyDays)
	if cfg.TimeoutSeconds <= 0 {
		cfg.TimeoutSeconds = defaultTimeoutSeconds
	}
	if cfg.CheckIntervalMinutes == nil {
		v := defaultCheckIntervalMinutes
		cfg.CheckIntervalMinutes = &v
	} else if *cfg.CheckIntervalMinutes < 0 {
		v := 0
		cfg.CheckIntervalMinutes = &v
	}
}

// normalizeNotifyDays drops negative and duplicate marks and sorts the rest
// from the furthest to the nearest.
func normalizeNotifyDays(days []int) []int {
	seen := make(map[int]bool)
	var out []int
	for _, d := range days {
		if d < 0 || seen[d] {
			continue
		}
		seen[d] = true
		out = append(out, d)
	}
	if len(out) == 0 {
		out = append(out, defaultNotifyDays...)
	}
	sort.Sort(sort.Reverse(sort.IntSlice(out)))
	return out
}

func resolveTargets(apps []App) []target {
	targets := make([]target, 0, len(apps))
	used := make(map[string]bool)
	for i, a := range apps {
		t := resolveTarget(a)
		if t.Name == "" {
			t.Name = fmt.Sprintf("app%d", i+1)
		}
		if used[t.Name] && t.Err == "" {
			t.Err = fmt.Sprintf("name %q is used by another app; give each app a unique name", t.Name)
		}
		used[t.Name] = true
		targets = append(targets, t)
	}
	return targets
}

func resolveTarget(a App) target {
	t := target{
		Name:     sanitizeName(a.Name),
		ClientID: strings.TrimSpace(a.ClientID),
		Scope:    strings.TrimSpace(a.Scope),
		Resource: strings.TrimSpace(a.Resource),
		secret:   a.ClientSecret,
	}
	if t.Name == "" {
		t.Name = sanitizeName(t.ClientID)
	}
	tenant := strings.TrimSpace(a.TenantID)
	tokenURL := strings.TrimSpace(a.TokenURL)
	graphURL := strings.TrimRight(strings.TrimSpace(a.GraphURL), "/")

	switch {
	case t.ClientID == "":
		t.Err = "client_id is not set"
	case t.secret == "":
		t.Err = "client_secret is not set"
	case tokenURL == "" && tenant == "":
		t.Err = "tenant_id is not set (or set token_url for an on-prem server)"
	}

	if tokenURL == "" {
		tokenURL = defaultLoginURL + "/" + url.PathEscape(tenant) + "/oauth2/v2.0/token"
		if graphURL == "" {
			graphURL = defaultGraphURL
		}
	}
	t.TokenURL = tokenURL
	t.GraphURL = graphURL

	if t.Err == "" {
		if u, err := url.Parse(tokenURL); err != nil || u.Scheme == "" || u.Host == "" {
			t.Err = fmt.Sprintf("token_url %q is not a valid URL", tokenURL)
		}
	}

	if t.Scope == "" && t.Resource == "" {
		if graphURL != "" {
			t.Scope = graphScope(graphURL)
		} else if t.Err == "" {
			t.Err = "scope or resource must be set when token_url is set without graph_url"
		}
	}

	exp, set, err := parseExpiresAt(a.ExpiresAt)
	switch {
	case err != nil:
		if t.Err == "" {
			t.Err = err.Error()
		}
	case set:
		t.ExpiresAt = &exp
		// The date is given, so Graph has nothing to add.
		t.GraphURL = ""
	}
	return t
}

// parseExpiresAt accepts expires_at as the YAML parser hands it over: a
// string, or a time.Time for an unquoted date or timestamp.
func parseExpiresAt(v any) (time.Time, bool, error) {
	switch x := v.(type) {
	case nil:
		return time.Time{}, false, nil
	case time.Time:
		if x.Location() == time.UTC && x.Hour() == 0 && x.Minute() == 0 && x.Second() == 0 && x.Nanosecond() == 0 {
			// A bare date: read it like the quoted form, in local time.
			return time.Date(x.Year(), x.Month(), x.Day(), 0, 0, 0, 0, time.Local), true, nil
		}
		return x, true, nil
	case string:
		if strings.TrimSpace(x) == "" {
			return time.Time{}, false, nil
		}
		t, err := parseExpiry(x)
		return t, err == nil, err
	}
	return time.Time{}, false, fmt.Errorf("expires_at %v is not a date; use YYYY-MM-DD", v)
}

func graphScope(graphURL string) string {
	return strings.TrimRight(graphURL, "/") + "/.default"
}

var expiryLayouts = []string{time.RFC3339, "2006-01-02 15:04:05", "2006-01-02 15:04", "2006-01-02"}

// parseExpiry reads expires_at. A bare date means the start of that day in
// local time, so the alarm errs on the early side.
func parseExpiry(s string) (time.Time, error) {
	s = strings.TrimSpace(s)
	for _, layout := range expiryLayouts {
		if t, err := time.ParseInLocation(layout, s, time.Local); err == nil {
			return t, nil
		}
	}
	return time.Time{}, fmt.Errorf("expires_at %q is not a date; use YYYY-MM-DD", s)
}

var unsafeNameChars = regexp.MustCompile(`[^A-Za-z0-9._-]+`)

// sanitizeName keeps names usable as alarm and state keys.
func sanitizeName(s string) string {
	return strings.Trim(unsafeNameChars.ReplaceAllString(strings.TrimSpace(s), "_"), "_")
}
