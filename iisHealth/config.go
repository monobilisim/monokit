package iisHealth

import (
	"errors"
	"fmt"
	"os"
	"path"
	"path/filepath"
	"runtime"
	"strings"

	"github.com/spf13/viper"
)

const (
	configName = "iis"

	defaultCertExpiryDays     = 14
	defaultCertTimeoutSeconds = 5
)

// Config mirrors iis.yml, which is optional: iisHealth runs with the defaults
// on every host where IIS is installed. It is read with its own viper
// instance, so keys from global.yml or another component's config cannot
// shadow it.
type Config struct {
	// CertExpiryDays is how many days before an HTTPS binding's certificate
	// expires the alarm is sent.
	CertExpiryDays     int   `mapstructure:"cert_expiry_days"`
	CertTimeoutSeconds int   `mapstructure:"cert_timeout_seconds"`
	CheckCertificates  *bool `mapstructure:"check_certificates"`
	// ExcludeAppPools and ExcludeSites name pools and sites that are not
	// alarmed. Matching ignores case; * and ? are wildcards.
	ExcludeAppPools []string `mapstructure:"exclude_app_pools"`
	ExcludeSites    []string `mapstructure:"exclude_sites"`
}

func defaultConfig() Config {
	return Config{
		CertExpiryDays:     defaultCertExpiryDays,
		CertTimeoutSeconds: defaultCertTimeoutSeconds,
	}
}

func (c Config) certificatesEnabled() bool {
	return c.CheckCertificates == nil || *c.CheckCertificates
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

// loadConfig reads iis.yml from the first of dirs that has it. Without one it
// returns the defaults; with an unreadable one it returns the defaults and
// the error.
func loadConfig(dirs ...string) (Config, error) {
	cfg := defaultConfig()

	v := viper.New()
	v.SetConfigName(configName)
	v.SetConfigType("yaml")
	for _, d := range dirs {
		v.AddConfigPath(d)
	}
	if err := v.ReadInConfig(); err != nil {
		if _, ok := errors.AsType[viper.ConfigFileNotFoundError](err); ok {
			return cfg, nil
		}
		return cfg, fmt.Errorf("read %s config: %w", configName, err)
	}
	if err := v.Unmarshal(&cfg); err != nil {
		return defaultConfig(), fmt.Errorf("parse %s config: %w", configName, err)
	}

	if cfg.CertExpiryDays <= 0 {
		cfg.CertExpiryDays = defaultCertExpiryDays
	}
	if cfg.CertTimeoutSeconds <= 0 {
		cfg.CertTimeoutSeconds = defaultCertTimeoutSeconds
	}
	return cfg, nil
}

// matchesAny reports whether name matches one of patterns. IIS names are
// case-insensitive, so the match is too.
func matchesAny(name string, patterns []string) bool {
	lower := strings.ToLower(name)
	for _, p := range patterns {
		p = strings.ToLower(strings.TrimSpace(p))
		if p == "" {
			continue
		}
		if ok, err := path.Match(p, lower); err == nil && ok {
			return true
		}
		if p == lower {
			return true
		}
	}
	return false
}
