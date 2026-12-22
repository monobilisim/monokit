package common

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"testing"

	"github.com/monobilisim/monokit/common"
)

// healthdb opens its database once per process, so all tests in this package
// share one temporary state directory.
func TestMain(m *testing.M) {
	dir, err := os.MkdirTemp("", "monokit-redmine-test")
	if err != nil {
		panic(err)
	}
	os.Setenv("XDG_STATE_HOME", dir)
	code := m.Run()
	os.RemoveAll(dir)
	os.Exit(code)
}

func TestTrackerIdFor(t *testing.T) {
	for service, want := range map[string]int{
		"cve_nginx":     18,
		"upcheck/nginx": 3,
		"disk":          7,
		"my_cve_check":  7,
	} {
		if got := trackerIdFor(service); got != want {
			t.Errorf("trackerIdFor(%q) = %d, want %d", service, got, want)
		}
	}
}

func TestCreateStoresOnlyAcceptedIssues(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("as root healthdb uses the system database")
	}

	tests := []struct {
		name, body, wantID string
		status             int
	}{
		{"accepted", `{"issue":{"id":42}}`, "42", http.StatusCreated},
		{"rejected", `{"errors":["Tracker is not included in the list"]}`, "", http.StatusUnprocessableEntity},
		{"undecodable", `not json`, "", http.StatusCreated},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			tracker := 0
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method != http.MethodPost {
					w.Write([]byte(`{"issues":[],"total_count":0}`))
					return
				}
				var sent struct {
					Issue struct {
						TrackerId int `json:"tracker_id"`
					} `json:"issue"`
				}
				json.NewDecoder(r.Body).Decode(&sent)
				tracker = sent.Issue.TrackerId
				w.WriteHeader(tt.status)
				w.Write([]byte(tt.body))
			}))
			defer srv.Close()

			old := common.Config
			defer func() { common.Config = old }()
			common.Config.Identifier = "acme-host"
			common.Config.Redmine.Enabled = true
			common.Config.Redmine.Url = srv.URL

			service := "cve_test_" + tt.name
			Create(service, "subject", "message")

			if tracker != 18 {
				t.Errorf("sent tracker_id = %d, want 18", tracker)
			}
			if id, _ := getIssueID(service); id != tt.wantID {
				t.Errorf("stored issue ID = %q, want %q", id, tt.wantID)
			}
		})
	}
}
