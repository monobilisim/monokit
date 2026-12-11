package entraHealth

import "time"

// Status values shown for an app.
const (
	StatusValid    = "Valid"
	StatusExpiring = "Expiring"
	StatusExpired  = "Expired"
	StatusError    = "Error"
)

// Expiry sources.
const (
	SourceGraph  = "graph"
	SourceConfig = "config"
)

// AppResult is what one check found out about an app's secret. The fields up
// to CheckedAt are cached between runs; the rest are derived on every run.
type AppResult struct {
	Name     string `json:"name"`
	ClientID string `json:"clientId"`
	Endpoint string `json:"endpoint"` // host of the token endpoint

	// TokenOK is true when the token endpoint accepted the secret.
	TokenOK bool `json:"tokenOk"`
	// Expired is true when the token endpoint rejected the secret as expired.
	Expired bool `json:"expired,omitempty"`

	AppName      string     `json:"appName,omitempty"` // display name in Entra ID
	SecretName   string     `json:"secretName,omitempty"`
	SecretHint   string     `json:"secretHint,omitempty"`
	ExpiresAt    *time.Time `json:"expiresAt,omitempty"`
	NeverExpires bool       `json:"neverExpires,omitempty"`
	ExpirySource string     `json:"expirySource,omitempty"`
	// Note flags a secret that could not be told apart from the app's others.
	Note string `json:"note,omitempty"`

	// Problem is why the secret could not be fully checked.
	Problem string `json:"problem,omitempty"`
	// Transient marks a Problem that may clear on its own; such a result is
	// not cached, so the next run asks again.
	Transient bool      `json:"transient,omitempty"`
	CheckedAt time.Time `json:"checkedAt"`

	DaysLeft *int   `json:"daysLeft,omitempty"`
	Status   string `json:"status"`
}

// expiryKnown reports whether the result says when, or whether, the secret
// expires.
func (r *AppResult) expiryKnown() bool {
	return r.Expired || r.ExpiresAt != nil || r.NeverExpires
}

// HealthData is the output of one entraHealth run.
type HealthData struct {
	Apps        []AppResult `json:"apps"`
	NotifyDays  []int       `json:"notifyDays,omitempty"`
	Error       string      `json:"error,omitempty"`
	LastChecked string      `json:"lastChecked"`
}
