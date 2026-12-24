package iisHealth

import "time"

// Certificate status values.
const (
	CertValid    = "Valid"
	CertExpiring = "Expiring"
	CertExpired  = "Expired"
	CertError    = "Error"
)

// HealthData is the output of one iisHealth run.
type HealthData struct {
	Installed      bool          `json:"installed"`
	Services       []ServiceInfo `json:"services"`
	AppPools       []AppPool     `json:"appPools"`
	Sites          []Site        `json:"sites"`
	Certificates   []CertInfo    `json:"certificates"`
	CertExpiryDays int           `json:"certExpiryDays"`
	// Error is why IIS could not be read; the other fields may be partial.
	Error string `json:"error,omitempty"`
	// ConfigError is why iis.yml could not be read; defaults were used.
	ConfigError string `json:"configError,omitempty"`
	LastChecked string `json:"lastChecked"`
}

// ServiceInfo is the state of one of the Windows services IIS runs on.
type ServiceInfo struct {
	Name        string `json:"name"`
	DisplayName string `json:"displayName"`
	Installed   bool   `json:"installed"`
	State       string `json:"state"`     // Running, Stopped, ...
	StartType   string `json:"startType"` // Automatic, Manual, Disabled
}

func (s ServiceInfo) running() bool { return s.State == "Running" }

func (s ServiceInfo) disabled() bool { return s.StartType == "Disabled" }

// AppPool is an IIS application pool.
type AppPool struct {
	Name     string `json:"name"`
	State    string `json:"state"` // Started, Starting, Stopping, Stopped, Unknown
	Runtime  string `json:"runtime,omitempty"`
	Pipeline string `json:"pipeline,omitempty"`
	// AutoStart is false when IIS is configured not to start the pool.
	AutoStart bool `json:"autoStart"`
	// Apps are the applications the pool serves, e.g. "Default Web Site/".
	Apps     []string `json:"apps,omitempty"`
	Excluded bool     `json:"excluded,omitempty"`
	// Alarm is true when the pool is down and should be running.
	Alarm bool `json:"alarm"`
	// LastEvent is the newest WAS event about a pool that is alarmed, which
	// usually says why it stopped.
	LastEvent *Event `json:"lastEvent,omitempty"`
}

// Site is an IIS web site.
type Site struct {
	Name  string `json:"name"`
	ID    string `json:"id"`
	State string `json:"state"`
	// ServerAutoStart is false when IIS is configured not to start the site.
	ServerAutoStart bool      `json:"serverAutoStart"`
	Bindings        []Binding `json:"bindings"`
	Excluded        bool      `json:"excluded,omitempty"`
	// Alarm is true when the site is down and should be running.
	Alarm bool `json:"alarm"`
}

// Binding is one binding of a site.
type Binding struct {
	Protocol string `json:"protocol"`
	// Information is IIS's "ip:port:host" string.
	Information string `json:"bindingInformation"`
	SslFlags    int    `json:"sslFlags,omitempty"`
}

func (b Binding) String() string { return b.Protocol + "/" + b.Information }

// CertInfo is the certificate served on one HTTPS binding.
type CertInfo struct {
	// Endpoint names the binding, e.g. "https://www.example.com:443".
	Endpoint string `json:"endpoint"`
	// Address and ServerName are what the check connected to.
	Address    string     `json:"address"`
	ServerName string     `json:"serverName,omitempty"`
	Sites      []string   `json:"sites"`
	Subject    string     `json:"subject,omitempty"`
	Issuer     string     `json:"issuer,omitempty"`
	NotAfter   *time.Time `json:"notAfter,omitempty"`
	DaysLeft   *int       `json:"daysLeft,omitempty"`
	Status     string     `json:"status"`
	Problem    string     `json:"problem,omitempty"`
}

// Event is a Windows event log entry.
type Event struct {
	ID      int       `json:"id"`
	Time    time.Time `json:"time"`
	Message string    `json:"message"`
}
