//go:build linux

package garageHealth

import (
	"fmt"
	"net"
	"os"
	"strconv"
	"strings"

	toml "github.com/pelletier/go-toml/v2"
)

const (
	defaultAdminURL = "http://127.0.0.1:3903"
	defaultRPCPort  = 3901
)

var defaultTomlPaths = []string{
	"/etc/garage/config.toml",
	"/etc/garage.toml",
}

type GarageTomlConfig struct {
	ConfigPath    string
	DBEngine      string
	MetadataDir   string
	DataDirs      []string
	RPCBindAddr   string
	RPCPort       int
	AdminBindAddr string
	AdminURL      string
	AdminToken    string
	MetricsToken  string
}

type rawGarageToml struct {
	DBEngine    string `toml:"db_engine"`
	MetadataDir string `toml:"metadata_dir"`
	DataDir     any    `toml:"data_dir"`
	RPCBindAddr string `toml:"rpc_bind_addr"`
	Admin       struct {
		APIBindAddr      string `toml:"api_bind_addr"`
		AdminToken       string `toml:"admin_token"`
		AdminTokenFile   string `toml:"admin_token_file"`
		MetricsToken     string `toml:"metrics_token"`
		MetricsTokenFile string `toml:"metrics_token_file"`
	} `toml:"admin"`
}

// DiscoverTomlPath prefers /etc/garage/config.toml because some nodes keep a stale /etc/garage.toml.
func DiscoverTomlPath(override string) (string, error) {
	if override != "" {
		if _, err := os.Stat(override); err != nil {
			return "", fmt.Errorf("garage config %s: %w", override, err)
		}
		return override, nil
	}
	for _, p := range defaultTomlPaths {
		if _, err := os.Stat(p); err == nil {
			return p, nil
		}
	}
	return "", fmt.Errorf("garage config not found in %s", strings.Join(defaultTomlPaths, ", "))
}

func ParseGarageToml(path string) (*GarageTomlConfig, error) {
	rawBytes, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("read %s: %w", path, err)
	}
	cfg, err := ParseGarageTomlBytes(rawBytes)
	if err != nil {
		return nil, fmt.Errorf("parse %s: %w", path, err)
	}
	cfg.ConfigPath = path
	return cfg, nil
}

func ParseGarageTomlBytes(data []byte) (*GarageTomlConfig, error) {
	var raw rawGarageToml
	if err := toml.Unmarshal(data, &raw); err != nil {
		return nil, err
	}

	out := &GarageTomlConfig{
		DBEngine:      strings.ToLower(strings.TrimSpace(raw.DBEngine)),
		MetadataDir:   strings.TrimSpace(raw.MetadataDir),
		RPCBindAddr:   strings.TrimSpace(raw.RPCBindAddr),
		RPCPort:       extractPort(raw.RPCBindAddr, defaultRPCPort),
		AdminBindAddr: strings.TrimSpace(raw.Admin.APIBindAddr),
		AdminURL:      bindAddrToURL(raw.Admin.APIBindAddr, defaultAdminURL),
	}

	out.DataDirs = parseDataDirs(raw.DataDir)
	out.AdminToken = resolveToken("", raw.Admin.AdminToken, raw.Admin.AdminTokenFile, "GARAGE_ADMIN_TOKEN")
	out.MetricsToken = resolveToken("", raw.Admin.MetricsToken, raw.Admin.MetricsTokenFile, "GARAGE_METRICS_TOKEN")

	return out, nil
}

func parseDataDirs(v any) []string {
	var dirs []string
	switch typed := v.(type) {
	case string:
		if s := strings.TrimSpace(typed); s != "" {
			dirs = append(dirs, s)
		}
	case []any:
		for _, item := range typed {
			switch elem := item.(type) {
			case string:
				if s := strings.TrimSpace(elem); s != "" {
					dirs = append(dirs, s)
				}
			case map[string]any:
				if p, ok := elem["path"].(string); ok {
					if s := strings.TrimSpace(p); s != "" {
						dirs = append(dirs, s)
					}
				}
			}
		}
	}
	return dirs
}

func resolveToken(override, inline, filePath, envName string) string {
	if s := strings.TrimSpace(override); s != "" {
		return s
	}
	if s := strings.TrimSpace(inline); s != "" {
		return s
	}
	if p := strings.TrimSpace(filePath); p != "" {
		if b, err := os.ReadFile(p); err == nil {
			if s := strings.TrimSpace(string(b)); s != "" {
				return s
			}
		}
	}
	if envName != "" {
		if s := strings.TrimSpace(os.Getenv(envName)); s != "" {
			return s
		}
	}
	return ""
}

func bindAddrToURL(bindAddr, fallback string) string {
	addr := strings.TrimSpace(bindAddr)
	if addr == "" {
		return fallback
	}
	if strings.HasPrefix(addr, "http://") || strings.HasPrefix(addr, "https://") {
		return strings.TrimRight(addr, "/")
	}
	host, port, err := net.SplitHostPort(addr)
	if err != nil {
		return fallback
	}
	if host == "" || host == "0.0.0.0" || host == "::" {
		host = "127.0.0.1"
	}
	return "http://" + net.JoinHostPort(host, port)
}

func extractPort(bindAddr string, fallback int) int {
	addr := strings.TrimSpace(bindAddr)
	if addr == "" {
		return fallback
	}
	_, portStr, err := net.SplitHostPort(addr)
	if err != nil {
		return fallback
	}
	p, err := strconv.Atoi(portStr)
	if err != nil || p <= 0 || p > 65535 {
		return fallback
	}
	return p
}
