//go:build plugin

package k8sHealth

import (
	"fmt"
	"time"

	"github.com/monobilisim/monokit/common" // For ConfInit, ConfExists
	"github.com/rs/zerolog/log"
	"github.com/spf13/viper"
)

// K8sHealthProvider implements the health.Provider interface.
// It's defined here to be accessible by both plugin and non-plugin builds.
type K8sHealthProvider struct{}

// Name returns the name of the provider
func (p *K8sHealthProvider) Name() string {
	return "k8sHealth"
}

// Collect gathers Kubernetes health data.
// The 'hostname' parameter is used for context but k8s data is cluster-wide.
// Note: This method relies on functions (e.g., getKubeconfigPath, InitClientset, collectK8sHealthData)
// and variables (e.g., clientset) that might need to be made accessible/exported
// from other files in the k8sHealth package if they are not already.
func (p *K8sHealthProvider) Collect(hostname string) (interface{}, error) {
	// Initialize config if not already done
	if !k8sConfigLoaded {
		log.Debug().
			Str("component", "k8sHealth").
			Str("operation", "Collect").
			Str("action", "config_check").
			Msg(fmt.Sprintf("Before config load: K8sHealthConfig.Alarm.Enabled=%v (effective=%v)", K8sHealthConfig.Alarm.Enabled, isK8sAlarmEnabled()))
		if common.ConfExists("k8s") {
			log.Debug().Str("component", "k8sHealth").Str("operation", "Collect").Str("action", "config_exists").Msg("k8s config file exists, loading...")
			// Use our clean config loader to avoid global Viper state pollution
			if err := loadK8sConfig(); err != nil {
				log.Error().Err(err).Str("component", "k8sHealth").Str("operation", "Collect").Str("action", "load_config_failed").Msg("Failed to load k8s config")
			} else {
				log.Debug().Str("component", "k8sHealth").Str("operation", "Collect").Str("action", "config_loaded").Msg("k8s config loaded successfully")
			}
		} else {
			log.Debug().Str("component", "k8sHealth").Str("operation", "Collect").Str("action", "config_not_found").Msg("k8s config file not found")
		}
		k8sConfigLoaded = true // Mark as loaded regardless of success/failure to avoid repeated attempts
	}

	// Initialize clientset if not already done.
	// These functions/variables (clientset, getKubeconfigPath, InitClientset, collectK8sHealthData)
	// are expected to be available from the k8sHealth package (e.g., defined in k8s.go or main.go and exported).
	// If they are not, this will cause a compile error that we'll address next.
	if Clientset == nil { // Expects global 'Clientset *kubernetes.Clientset' from k8s.go
		kubeconfigPath := GetKubeconfigPath("") // Call exported func from k8s.go
		InitClientset(kubeconfigPath)           // Call exported func from k8s.go (already was)
	}

	return CollectK8sHealthData(), nil // Call exported func from k8s.go
}

// Ensure the original import "time" is preserved and Go tooling will merge/format correctly.
// The line directive was to insert after line 3, which had "import \"time\"".
// The closing parenthesis for imports is added above.

// Config holds configuration specific to k8sHealth checks,
// typically loaded from a YAML file (e.g., k8s.yml).
type Config struct {
	K8s struct {
		Floating_ips         []string
		Ingress_floating_ips []string
		Enable_cert_manager  *bool    // nil = auto-detect, true/false = force
		Enable_kube_vip      *bool    // nil = auto-detect, true/false = force
		Taint                *bool    // nil = true (default), false = skip check
		Check_namespaces     []string `mapstructure:"namespaces"`
		// Excluded_namespaces lists namespaces whose pods raise no pod, container
		// or failed workload alarms. Their health is still collected.
		Excluded_namespaces []string

		// Cluster_name labels cluster-wide alarms. Empty = derived from the
		// identifier by dropping its last "-" segment (mono-ist2-rke2-m1 ->
		// mono-ist2-rke2), or the identifier itself when running in-cluster.
		Cluster_name string
		// Single_reporter elects one host through a Lease to send cluster-wide
		// alarms, instead of every master sending the same one. nil = true.
		Single_reporter *bool
		// Reporter_lease_seconds is how long the elected reporter keeps the role
		// without renewing it. Must be well above the daemon frequency. nil = 300.
		Reporter_lease_seconds *int
	}

	Alarm struct {
		Enabled    *bool    `mapstructure:"enabled"`
		Interval   *float64 `mapstructure:"interval"`
		UpInterval *float64 `mapstructure:"up_interval"`
	}

	// EOL controls the Kubernetes End-of-Life check that queries
	// https://endoflife.date/api/kubernetes.json and compares the
	// running server version against the upstream cycle.
	EOL struct {
		Enabled  *bool `mapstructure:"enabled"`   // nil = true (default)
		WarnDays *int  `mapstructure:"warn_days"` // nil = 180 days warning before EOL
	} `mapstructure:"eol"`

	// EtcdBackup controls the etcd backup consistency check for RKE2 environments.
	// It verifies that RKE2's automatic etcd snapshots exist and are valid.
	EtcdBackup struct {
		Enabled     *bool `mapstructure:"enabled"`       // nil = true on RKE2 master nodes
		MaxAgeHours *int  `mapstructure:"max_age_hours"` // nil = 25 hours (RKE2 default interval is 12h)
	} `mapstructure:"etcd_backup"`

	// KubeconfigCert controls the check that inspects the expiry of the
	// client certificate(s) embedded in (or referenced by) the local
	// kubeconfig file. These are the certs monokit auto-renews and
	// redistributes to other masters, but static integrations (Uptime Kuma,
	// GitLab, ...) that were configured with a copy of them need manual
	// updates before they expire.
	KubeconfigCert struct {
		Enabled  *bool `mapstructure:"enabled"`   // nil = true (default)
		WarnDays *int  `mapstructure:"warn_days"` // nil = 30 days warning before expiry
	} `mapstructure:"kubeconfig_cert"`
}

// K8sHealthConfig is the global instance of the k8sHealth configuration.
// This will be populated by the plugin's main or init function.
var K8sHealthConfig Config

// k8sConfigLoaded tracks whether we've attempted to load the config to avoid reloading
var k8sConfigLoaded bool

// loadK8sConfig loads the k8s configuration using a fresh Viper instance
// This avoids global Viper state pollution that affects boolean parsing
func loadK8sConfig() error {
	v := viper.New()
	v.SetConfigName("k8s")
	v.AddConfigPath("/etc/mono")
	v.SetConfigType("yaml")
	v.SetDefault("alarm.interval", 3) // Match the default from common.ConfInit

	if err := v.ReadInConfig(); err != nil {
		return fmt.Errorf("failed to read config: %w", err)
	}

	// Backward compatibility: honor legacy send_alarm flag if alarm.enabled is not set
	if !v.IsSet("alarm.enabled") && v.IsSet("send_alarm") {
		v.Set("alarm.enabled", v.GetBool("send_alarm"))
	}
	// Default to global alarm setting when not explicitly configured for k8sHealth
	if !v.IsSet("alarm.enabled") {
		v.SetDefault("alarm.enabled", common.Config.Alarm.Enabled)
	}

	if !v.IsSet("eol.enabled") {
		v.SetDefault("eol.enabled", true)
	}
	if !v.IsSet("eol.warn_days") {
		v.SetDefault("eol.warn_days", 180)
	}
	if !v.IsSet("etcd_backup.max_age_hours") {
		v.SetDefault("etcd_backup.max_age_hours", 25)
	}

	if !v.IsSet("kubeconfig_cert.enabled") {
		v.SetDefault("kubeconfig_cert.enabled", true)
	}
	if !v.IsSet("kubeconfig_cert.warn_days") {
		v.SetDefault("kubeconfig_cert.warn_days", 30)
	}

	if err := v.Unmarshal(&K8sHealthConfig); err != nil {
		return fmt.Errorf("failed to unmarshal config: %w", err)
	}

	return nil
}

// RKE2Info holds the information collected by the RKE2 checker functionality
// and is used for RKE2-specific health checks within k8sHealth.
type RKE2Info struct {
	IsRKE2Environment bool   `json:"isRke2Environment"`
	ClusterName       string `json:"clusterName"`
	CurrentVersion    string `json:"currentVersion"`
	IsMasterNode      bool   `json:"isMasterNode"`
	Error             string `json:"error,omitempty"`
}

// --- UI Data Structures ---

type EtcdSnapshotInfo struct {
	Filename string    `json:"filename"`
	Path     string    `json:"path"`
	Size     int64     `json:"size"`
	ModTime  time.Time `json:"modTime"`
	IsValid  bool      `json:"isValid"`
	Error    string    `json:"error,omitempty"`
	Hash     string    `json:"hash,omitempty"`
	Revision int64     `json:"revision,omitempty"`
	TotalKey int64     `json:"totalKey,omitempty"`
}

type EtcdMemberInfo struct {
	ID         string   `json:"id"`
	Name       string   `json:"name"`
	IsLeader   bool     `json:"isLeader"`
	PeerURLs   []string `json:"peerURLs"`
	ClientURLs []string `json:"clientURLs"`
}

type EtcdClusterStatus struct {
	Healthy     bool             `json:"healthy"`
	Checked     bool             `json:"checked"`
	Skipped     bool             `json:"skipped"`
	SkipReason  string           `json:"skipReason,omitempty"`
	Version     string           `json:"version,omitempty"`
	DbSize      int64            `json:"dbSize"`
	DbSizeInUse int64            `json:"dbSizeInUse"`
	Revision    int64            `json:"revision"`
	RaftTerm    uint64           `json:"raftTerm"`
	RaftIndex   uint64           `json:"raftIndex"`
	LeaderName  string           `json:"leaderName,omitempty"`
	LeaderID    uint64           `json:"leaderID"`
	MemberCount int              `json:"memberCount"`
	Members     []EtcdMemberInfo `json:"members,omitempty"`
	HealthTook  string           `json:"healthTook,omitempty"`
	Error       string           `json:"error,omitempty"`
}

type EtcdBackupHealth struct {
	Checked          bool               `json:"checked"`
	Skipped          bool               `json:"skipped"`
	SkipReason       string             `json:"skipReason,omitempty"`
	SnapshotDir      string             `json:"snapshotDir"`
	TotalSnapshots   int                `json:"totalSnapshots"`
	ValidSnapshots   int                `json:"validSnapshots"`
	InvalidSnapshots int                `json:"invalidSnapshots"`
	LatestSnapshot   *EtcdSnapshotInfo  `json:"latestSnapshot,omitempty"`
	OldestSnapshot   *EtcdSnapshotInfo  `json:"oldestSnapshot,omitempty"`
	Snapshots        []EtcdSnapshotInfo `json:"snapshots,omitempty"`
	MaxAgeHours      int                `json:"maxAgeHours"`
	IsLatestTooOld   bool               `json:"isLatestTooOld"`
	Error            string             `json:"error,omitempty"`
}

// K8sHealthData holds all collected Kubernetes health information for UI rendering
type K8sHealthData struct {
	ClusterAlarms    *ClusterAlarmInfo
	Nodes            []NodeHealthInfo
	Pods             []PodHealthInfo
	FailedWorkloads  []FailedWorkloadInfo
	Rke2IngressNginx *Rke2IngressNginxHealth
	CertManager      *CertManagerHealth
	KubeVip          *KubeVipHealth
	ClusterApiCert   *ClusterApiCertHealth
	KubeconfigCert   *KubeconfigCertHealth
	RKE2Info         *RKE2Info
	KubernetesEOL    *KubernetesEOLInfo
	EtcdCluster      *EtcdClusterStatus
	EtcdBackup       *EtcdBackupHealth
	ComplianceChecks *ComplianceCheckResults
	LastChecked      string
	Errors           []string
}

// NodeHealthInfo holds information about a Kubernetes node
type NodeHealthInfo struct {
	Name       string
	Role       string // "master" or "worker"
	Status     string // e.g., "Ready", "NotReady"
	Reason     string // e.g., "KubeletReady", "MemoryPressure"
	IsReady    bool
	Conditions []string // problem conditions, e.g. "DiskPressure (kubelet has disk pressure)"
}

// ClusterAlarmInfo records who sends this cluster's cluster-wide alarms.
type ClusterAlarmInfo struct {
	ClusterName string `json:"clusterName"`
	Identity    string `json:"identity"`         // this host's identity in the reporter lease
	IsReporter  bool   `json:"isReporter"`       // whether this host sends cluster-wide alarms
	Holder      string `json:"holder,omitempty"` // current reporter when it is another host
	Mode        string `json:"mode"`             // "lease", "single" (election off / in-cluster) or "fallback" (lease error)
	Error       string `json:"error,omitempty"`
}

// FailedWorkloadInfo groups the terminal (Failed) pods of one controller, so an
// eviction or crash loop that keeps creating new pods is reported once per workload
// instead of once per pod name.
type FailedWorkloadInfo struct {
	Namespace  string               `json:"namespace"`
	Kind       string               `json:"kind"` // Deployment, StatefulSet, DaemonSet, Job, ReplicaSet, ...
	Name       string               `json:"name"`
	FailedPods int                  `json:"failedPods"`
	Causes     []FailureCause       `json:"causes"` // most common first
	Nodes      []FailedWorkloadNode `json:"nodes"`  // most affected first
	// AlarmIgnored is set when a pod of the workload is excluded from alarms.
	AlarmIgnored bool `json:"alarmIgnored,omitempty"`
}

// FailureCause is a distinct pod status reason and message (as shown by
// kubectl describe pod) and how many of the workload's pods reported it.
type FailureCause struct {
	Reason  string `json:"reason"`  // e.g. Evicted
	Message string `json:"message"` // e.g. The node had condition: [DiskPressure]
	Pods    int    `json:"pods"`
}

// FailedWorkloadNode is a node a workload's pods failed on, with the node's
// current problem conditions (the usual root cause of evictions).
type FailedWorkloadNode struct {
	Name       string   `json:"name"`
	Pods       int      `json:"pods"`
	Conditions []string `json:"conditions,omitempty"`
}

// PodHealthInfo holds information about a Kubernetes pod
type PodHealthInfo struct {
	Namespace         string
	Name              string
	Phase             string // e.g., "Running", "Pending", "Failed", "Succeeded"
	IsProblem         bool   // True if phase is not Running or Succeeded (and not Pending for too long)
	ContainerStates   []ContainerHealthInfo
	DeletionCandidate bool   // True if log file exists but pod doesn't (from CheckPodRunningLogs)
	Workload          string // "Kind/name" when the pod is a Failed pod summarized in FailedWorkloads
}

// ContainerHealthInfo holds information about a container within a pod
type ContainerHealthInfo struct {
	Name    string
	State   string // e.g., "Running", "Waiting", "Terminated"
	Reason  string // e.g., "Completed", "CrashLoopBackOff", "ImagePullBackOff"
	Message string
	IsReady bool // Simplified: true if Running
}

// Rke2IngressNginxHealth holds information about RKE2 Ingress Nginx
type Rke2IngressNginxHealth struct {
	ManifestAvailable     bool
	ManifestPath          string
	PublishServiceEnabled *bool // Pointer to distinguish between false and not set
	ServiceEnabled        *bool // Pointer to distinguish between false and not set
	FloatingIPChecks      []FloatingIPCheck
	Error                 string
}

// FloatingIPCheck holds information about a floating IP check
type FloatingIPCheck struct {
	IP          string
	StatusCode  int
	IsAvailable bool   // True if status code is expected (e.g., 404 for ingress default backend)
	TestType    string // "ingress" or "kube-vip"
}

// KubeVipConfigCheck captures whether RKE2 config.yaml is using the kube-vip floating IP
type KubeVipConfigCheck struct {
	ConfigPath      string
	ServerValue     string
	UsesFloatingIP  bool
	FloatingIPs     []string
	MasterNodeCount int
	Executed        bool
	Reason          string
	Error           string
}

// CertManagerHealth holds information about Cert-Manager
type CertManagerHealth struct {
	NamespaceAvailable bool
	Certificates       []CertificateInfo
	Error              string
}

// CertificateInfo holds information about a cert-manager.io/Certificate
type CertificateInfo struct {
	Name    string
	IsReady bool
	Reason  string
	Message string
}

// KubeVipHealth holds information about Kube-VIP
type KubeVipHealth struct {
	PodsAvailable       bool
	FloatingIPChecks    []FloatingIPCheck
	DetectedFloatingIPs []string
	ConfigCheck         *KubeVipConfigCheck
	Error               string
}

// ClusterApiCertHealth holds information about the Kube API server certificate
type ClusterApiCertHealth struct {
	CertFileAvailable bool
	CertFilePath      string
	IsExpired         bool
	NotAfter          time.Time
	Error             string
}

// KubeconfigCertEntry holds expiry information for a single client
// certificate found in the kubeconfig file (one per "user" entry).
type KubeconfigCertEntry struct {
	UserName        string    `json:"userName"`
	NotAfter        time.Time `json:"notAfter"`
	DaysUntilExpiry int       `json:"daysUntilExpiry"`
	IsExpired       bool      `json:"isExpired"`
	IsExpiringSoon  bool      `json:"isExpiringSoon"`
	Error           string    `json:"error,omitempty"`
}

// KubeconfigCertHealth holds the result of checking the expiry of the
// client certificate(s) embedded in (or referenced by) the local kubeconfig
// file used to talk to the cluster — as opposed to the API server's own
// serving certificate (see ClusterApiCertHealth). These client certs are
// typically invisible to external static integrations (Uptime Kuma,
// GitLab, ...), so operators need advance warning to update them manually.
type KubeconfigCertHealth struct {
	Checked        bool                  `json:"checked"`
	Skipped        bool                  `json:"skipped"`
	SkipReason     string                `json:"skipReason,omitempty"`
	KubeconfigPath string                `json:"kubeconfigPath,omitempty"`
	WarnDays       int                   `json:"warnDays"`
	Entries        []KubeconfigCertEntry `json:"entries,omitempty"`
	Error          string                `json:"error,omitempty"`
}

// KubernetesEOLInfo holds the result of the Kubernetes End-of-Life check
// against https://endoflife.date/api/kubernetes.json.
type KubernetesEOLInfo struct {
	Checked        bool      `json:"checked"`
	Skipped        bool      `json:"skipped"`
	SkipReason     string    `json:"skipReason,omitempty"`
	RawVersion     string    `json:"rawVersion"`
	CurrentVersion string    `json:"currentVersion"`
	Cycle          string    `json:"cycle"`
	LatestInCycle  string    `json:"latestInCycle"`
	EOLDate        time.Time `json:"eolDate"`
	SupportDate    time.Time `json:"supportDate,omitempty"`
	DaysUntilEOL   int       `json:"daysUntilEol"`
	IsEOL          bool      `json:"isEol"`
	IsNearEOL      bool      `json:"isNearEol"`
	WarnDays       int       `json:"warnDays"`
	Error          string    `json:"error,omitempty"`
}

// ComplianceItem holds the result of a single compliance check
type ComplianceItem struct {
	Resource string // e.g., "namespace/name" or "node-name"
	Status   bool   // true = Pass, false = Fail
	Message  string // Detailed message or error
}

// ComplianceCheckResults holds all compliance check results
type ComplianceCheckResults struct {
	TopologySkew      []ComplianceItem
	ReplicaCount      []ComplianceItem
	ImagePull         []ComplianceItem
	MasterTaint       []ComplianceItem
	LegacyMasterTaint []ComplianceItem
}

// PodLogCheckInfo is removed as per user request
// type PodLogCheckInfo struct {
// LogFileName  string
// PodName      string
// PodNamespace string
// PodExists    bool
// Message      string
// }

// Helper to add an error to K8sHealthData
func (khd *K8sHealthData) AddError(err string) {
	if err != "" {
		khd.Errors = append(khd.Errors, err)
	}
}
