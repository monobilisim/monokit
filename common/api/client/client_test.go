package client

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/monobilisim/monokit/common"
	"github.com/shirou/gopsutil/v4/net"
	"github.com/spf13/viper"
)

func restoreSendReqShims(t *testing.T) (origSync func(string), origGetReq func(string) (map[string]any, error), origGetInstalled func() string) {
	origSyncFn := syncConfigFn
	origGetReqFn := getReqFn
	origGetInstalledFn := getInstalledComponents
	t.Cleanup(func() {
		syncConfigFn = origSyncFn
		getReqFn = origGetReqFn
		getInstalledComponents = origGetInstalledFn
	})
	return origSyncFn, origGetReqFn, origGetInstalledFn
}

func TestSendReq_Baseline(t *testing.T) {
	restoreSendReqShims(t)

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == "GET" && strings.HasPrefix(r.URL.Path, "/api/v1/hosts/"):
			w.Write([]byte(`{"disabledComponents":"test-disable","groups":"test-group"}`))
		case r.Method == "POST" && r.URL.Path == "/api/v1/hosts":
			w.Write([]byte(`{"host":{},"apiKey":""}`))
		default:
			http.Error(w, "not found", http.StatusNotFound)
		}
	}))
	defer srv.Close()
	ClientConf = Client{URL: srv.URL, HTTPClient: srv.Client()}

	syncConfigFn = func(string) {}
	getReqFn = func(_ string) (map[string]any, error) {
		return map[string]interface{}{
			"disabledComponents": "test-disable",
			"groups":             "test-group",
		}, nil
	}
	getInstalledComponents = func() string { return "osHealth::demoComp" }

	os.Setenv("MONOKIT_TEST_IDENTIFIER", "testhost-abc")

	// Also set Config.Identifier to match fallback paths
}

func TestGetCPUCores(t *testing.T) {
	n := GetCPUCores()
	if n <= 0 {
		t.Errorf("CPUCores should be >0, got %d", n)
	}
}

func TestGetRAM(t *testing.T) {
	ram := GetRAM()
	if ram == "" || len(ram) < 2 {
		t.Errorf("GetRAM returned empty or too short string: %q", ram)
	}
}

/* Duplicate TestGetIP removed by Kilo Code */

func TestGetOS(t *testing.T) {
	osname := GetOS()
	if osname == "" || len(osname) < 2 {
		t.Errorf("GetOS empty or too short: %q", osname)
	}
}

// Test GetServiceStatus with various scenarios
func TestGetServiceStatus_Success(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Write([]byte(`{"status":"enabled","wantsUpdateTo":"v2.0.0"}`))
	}))
	defer srv.Close()

	ClientConf = Client{URL: srv.URL, HTTPClient: srv.Client()}

	status, updateVersion := GetServiceStatus("testservice")
	if !status {
		t.Errorf("Expected status to be true, got false")
	}
	if updateVersion != "v2.0.0" {
		t.Errorf("Expected updateVersion to be 'v2.0.0', got %q", updateVersion)
	}
}

func TestGetServiceStatus_Disabled(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Write([]byte(`{"disabled":true}`))
	}))
	defer srv.Close()

	ClientConf = Client{URL: srv.URL, HTTPClient: srv.Client()}

	status, _ := GetServiceStatus("testservice")
	if status {
		t.Errorf("Expected status to be false, got true")
	}
}

func TestGetServiceStatus_NetworkError(t *testing.T) {
	ClientConf = Client{URL: "http://nonexistent.example.com", HTTPClient: &http.Client{}}

	status, updateVersion := GetServiceStatus("testservice")
	if !status {
		t.Errorf("Expected status to be true (default on error), got false")
	}
	if updateVersion != "" {
		t.Errorf("Expected empty updateVersion on error, got %q", updateVersion)
	}
}

func TestGetServiceStatus_InvalidJSON(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Write([]byte(`invalid json`))
	}))
	defer srv.Close()

	ClientConf = Client{URL: srv.URL, HTTPClient: srv.Client()}

	status, _ := GetServiceStatus("testservice")
	if !status {
		t.Errorf("Expected status to be true (default), got false")
	}
}

func TestGetServiceStatus_EmptyResponse(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Write([]byte(`{}`))
	}))
	defer srv.Close()

	ClientConf = Client{URL: srv.URL, HTTPClient: srv.Client()}

	status, _ := GetServiceStatus("testservice")
	if !status {
		t.Errorf("Expected status to be true (default), got false")
	}
}

func TestGetServiceStatus_HTTPError(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "Internal Server Error", http.StatusInternalServerError)
	}))
	defer srv.Close()

	ClientConf = Client{URL: srv.URL, HTTPClient: srv.Client()}

	status, _ := GetServiceStatus("testservice")
	if !status {
		t.Errorf("Expected status to be true (default on error), got false")
	}
}

// Test GetReq function
func TestGetReq_SuccessCase(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Write([]byte(`{"name":"testhost","status":"online"}`))
	}))
	defer srv.Close()

	ClientConf = Client{URL: srv.URL, HTTPClient: srv.Client()}

	result, err := GetReq("1")
	if err != nil {
		t.Errorf("Expected no error, got %v", err)
	}
	if result["name"] != "testhost" {
		t.Errorf("Expected name to be 'testhost', got %v", result["name"])
	}
}

func TestGetReq_HTTPError(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "Not Found", http.StatusNotFound)
	}))
	defer srv.Close()

	ClientConf = Client{URL: srv.URL, HTTPClient: srv.Client()}

	_, err := GetReq("1")
	if err == nil {
		t.Errorf("Expected error for HTTP 404, got nil")
	}
	if !strings.Contains(err.Error(), "404") {
		t.Errorf("Expected error to contain '404', got %v", err)
	}
}

func TestGetReq_NetworkError(t *testing.T) {
	ClientConf = Client{URL: "http://nonexistent.example.com", HTTPClient: &http.Client{}}

	_, err := GetReq("1")
	if err == nil {
		t.Errorf("Expected network error, got nil")
	}
}

func TestGetReq_InvalidURL(t *testing.T) {
	ClientConf = Client{URL: "://invalid-url", HTTPClient: &http.Client{}}

	_, err := GetReq("1")
	if err == nil {
		t.Errorf("Expected error for invalid URL, got nil")
	}
}

// Test GetHosts function
func TestGetHosts_SingleHost(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Write([]byte(`{"name":"testhost","status":"online"}`))
	}))
	defer srv.Close()

	ClientConf = Client{URL: srv.URL, HTTPClient: srv.Client()}
	AuthConfig = ClientAuth{Token: "test-token"}

	hosts := GetHosts("1", "testhost")
	if len(hosts) != 1 {
		t.Errorf("Expected 1 host, got %d", len(hosts))
	}
	if hosts[0].Name != "testhost" {
		t.Errorf("Expected host name 'testhost', got %q", hosts[0].Name)
	}
}

func TestGetHosts_MultipleHosts(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Write([]byte(`[{"name":"host1","status":"online"},{"name":"host2","status":"offline"}]`))
	}))
	defer srv.Close()

	ClientConf = Client{URL: srv.URL, HTTPClient: srv.Client()}

	hosts := GetHosts("1", "")
	if len(hosts) != 2 {
		t.Errorf("Expected 2 hosts, got %d", len(hosts))
	}
}

func TestGetHosts_NetworkError(t *testing.T) {
	ClientConf = Client{URL: "http://nonexistent.example.com", HTTPClient: &http.Client{}}

	hosts := GetHosts("1", "")
	if hosts != nil {
		t.Errorf("Expected nil hosts on network error, got %v", hosts)
	}
}

func TestGetHosts_HTTPError(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "Internal Server Error", http.StatusInternalServerError)
	}))
	defer srv.Close()

	ClientConf = Client{URL: srv.URL, HTTPClient: srv.Client()}

	hosts := GetHosts("1", "")
	if hosts != nil {
		t.Errorf("Expected nil hosts on HTTP error, got %v", hosts)
	}
}

func TestGetHosts_InvalidJSON(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Write([]byte(`invalid json`))
	}))
	defer srv.Close()

	ClientConf = Client{URL: srv.URL, HTTPClient: srv.Client()}

	hosts := GetHosts("1", "")
	if hosts != nil {
		t.Errorf("Expected nil hosts on invalid JSON, got %v", hosts)
	}
}

// Test Client.hc() method
func TestClient_hc(t *testing.T) {
	// Test with custom HTTP client
	customClient := &http.Client{}
	c := &Client{HTTPClient: customClient}
	if c.hc() != customClient {
		t.Errorf("Expected custom client, got default client")
	}

	// Test with nil HTTP client (should return default)
	c = &Client{}
	if c.hc() != http.DefaultClient {
		t.Errorf("Expected default client, got custom client")
	}
}

// Test getIdentifier function
func TestGetIdentifier_Environment(t *testing.T) {
	// Save original value
	originalValue := os.Getenv("MONOKIT_TEST_IDENTIFIER")
	defer func() {
		if originalValue != "" {
			os.Setenv("MONOKIT_TEST_IDENTIFIER", originalValue)
		} else {
			os.Unsetenv("MONOKIT_TEST_IDENTIFIER")
		}
	}()

	// Test with environment variable set
	os.Setenv("MONOKIT_TEST_IDENTIFIER", "test-env-id")
	if getIdentifier() != "test-env-id" {
		t.Errorf("Expected 'test-env-id', got %q", getIdentifier())
	}

	// Test with environment variable unset (should use fallback)
	os.Unsetenv("MONOKIT_TEST_IDENTIFIER")
	result := getIdentifier()
	if result == "" {
		t.Errorf("Expected non-empty identifier, got empty string")
	}
}

// Test error handling in GetIP function
func TestGetIP_ErrorHandling(t *testing.T) {
	// Save original function
	originalNetInterfacesFn := netInterfacesFn
	defer func() { netInterfacesFn = originalNetInterfacesFn }()

	// Mock function to return error
	netInterfacesFn = func() (net.InterfaceStatList, error) {
		return nil, io.ErrUnexpectedEOF
	}

	ip := GetIP()
	if ip != "" {
		t.Errorf("Expected empty IP on error, got %q", ip)
	}
}

// Test GetIP with no valid interfaces
func TestGetIP_NoValidInterfaces(t *testing.T) {
	// Save original function
	originalNetInterfacesFn := netInterfacesFn
	defer func() { netInterfacesFn = originalNetInterfacesFn }()

	// Mock function to return only loopback interface
	netInterfacesFn = func() (net.InterfaceStatList, error) {
		return []net.InterfaceStat{
			{Name: "lo", Addrs: []net.InterfaceAddr{{Addr: "127.0.0.1/8"}}},
		}, nil
	}

	ip := GetIP()
	if ip != "" {
		t.Errorf("Expected empty IP with only loopback, got %q", ip)
	}
}

func TestGetIP_SkipsInterfacesWithoutAddrs(t *testing.T) {
	orig := netInterfacesFn
	t.Cleanup(func() { netInterfacesFn = orig })

	netInterfacesFn = func() (net.InterfaceStatList, error) {
		return []net.InterfaceStat{
			{Name: "lo", Addrs: []net.InterfaceAddr{{Addr: "127.0.0.1/8"}}},
			{Name: "eth0"},
			{Name: "eth1", Addrs: []net.InterfaceAddr{{Addr: "10.0.0.5/24"}}},
		}, nil
	}

	if ip := GetIP(); ip != "10.0.0.5" {
		t.Errorf("Expected 10.0.0.5, got %q", ip)
	}
}

func TestSyncConfig_UsesConfiguredDirsWithoutClientInit(t *testing.T) {
	origConf := ClientConf
	origID := common.Config.Identifier
	t.Cleanup(func() {
		ClientConf = origConf
		common.Config.Identifier = origID
	})

	configDir := t.TempDir()
	hostKeyDir := t.TempDir()
	if err := os.WriteFile(filepath.Join(hostKeyDir, "sync-host"), []byte("secret-token"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(configDir, "local.yml"), []byte("local: true\n"), 0644); err != nil {
		t.Fatal(err)
	}

	var uploaded map[string]string
	var getAuth, putAuth string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/v1/host/config" {
			http.NotFound(w, r)
			return
		}
		switch r.Method {
		case http.MethodGet:
			getAuth = r.Header.Get("Authorization")
			_ = json.NewEncoder(w).Encode(map[string]string{"remote.yml": "remote: 1\n"})
		case http.MethodPut:
			putAuth = r.Header.Get("Authorization")
			_ = json.NewDecoder(r.Body).Decode(&uploaded)
			w.WriteHeader(http.StatusOK)
		}
	}))
	defer srv.Close()

	common.Config.Identifier = "sync-host"
	ClientConf = Client{
		URL:        srv.URL,
		HTTPClient: srv.Client(),
		ConfigDir:  configDir,
		HostKeyDir: hostKeyDir,
	}

	syncConfig("1")

	gotRemote, err := os.ReadFile(filepath.Join(configDir, "remote.yml"))
	if err != nil {
		t.Fatalf("expected remote.yml to be written: %v", err)
	}
	if string(gotRemote) != "remote: 1\n" {
		t.Errorf("unexpected remote.yml content: %q", string(gotRemote))
	}
	if getAuth != "secret-token" || putAuth != "secret-token" {
		t.Errorf("expected Authorization header on GET and PUT, got %q and %q", getAuth, putAuth)
	}
	if uploaded["local.yml"] != "local: true\n" || uploaded["remote.yml"] != "remote: 1\n" {
		t.Errorf("unexpected uploaded configs: %#v", uploaded)
	}
}

func TestClientConf_IgnoresDirFieldsFromYAML(t *testing.T) {
	v := viper.New()
	v.SetConfigType("yaml")
	yamlBody := "url: https://api.example.com\nconfigdir: /tmp/evil-config\nhostkeydir: /tmp/evil-keys\n"
	if err := v.ReadConfig(strings.NewReader(yamlBody)); err != nil {
		t.Fatal(err)
	}

	var cfg Client
	if err := v.Unmarshal(&cfg); err != nil {
		t.Fatal(err)
	}

	if cfg.URL != "https://api.example.com" {
		t.Errorf("expected URL to be populated, got %q", cfg.URL)
	}
	if cfg.ConfigDir != "" || cfg.HostKeyDir != "" {
		t.Errorf("expected ConfigDir and HostKeyDir to ignore YAML keys, got %q and %q", cfg.ConfigDir, cfg.HostKeyDir)
	}
}

func TestSyncConfig_RejectsPathTraversalFilenames(t *testing.T) {
	origConf := ClientConf
	origID := common.Config.Identifier
	t.Cleanup(func() {
		ClientConf = origConf
		common.Config.Identifier = origID
	})

	parentDir := t.TempDir()
	configDir := filepath.Join(parentDir, "mono")
	hostKeyDir := t.TempDir()

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet && r.URL.Path == "/api/v1/host/config" {
			_ = json.NewEncoder(w).Encode(map[string]string{
				"../escape.yml":  "evil",
				"sub/nested.yml": "evil",
				"safe.yml":       "ok: true\n",
			})
			return
		}
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()

	common.Config.Identifier = "sync-host"
	ClientConf = Client{
		URL:        srv.URL,
		HTTPClient: srv.Client(),
		ConfigDir:  configDir,
		HostKeyDir: hostKeyDir,
	}

	syncConfig("1")

	if _, err := os.Stat(filepath.Join(parentDir, "escape.yml")); !os.IsNotExist(err) {
		t.Fatalf("path traversal file should not be written outside configDir")
	}
	if _, err := os.Stat(filepath.Join(configDir, "sub", "nested.yml")); !os.IsNotExist(err) {
		t.Fatalf("nested path file should not be written")
	}
	got, err := os.ReadFile(filepath.Join(configDir, "safe.yml"))
	if err != nil {
		t.Fatalf("expected safe.yml to be written: %v", err)
	}
	if string(got) != "ok: true\n" {
		t.Errorf("unexpected safe.yml content: %q", string(got))
	}
}
