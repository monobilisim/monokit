package common

import (
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"testing"
)

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestAlarmGoogleChatWebhook(t *testing.T) {
	var gotQuery, gotText string
	orig := http.DefaultClient.Transport
	http.DefaultClient.Transport = roundTripFunc(func(r *http.Request) (*http.Response, error) {
		gotQuery = r.URL.RawQuery
		var body struct{ Text string }
		_ = json.NewDecoder(r.Body).Decode(&body)
		gotText = body.Text
		return &http.Response{
			StatusCode: http.StatusOK,
			Body:       io.NopCloser(strings.NewReader(`{"name":"spaces/X/messages/Y","text":"x"}`)),
			Header:     make(http.Header),
		}, nil
	})
	t.Cleanup(func() { http.DefaultClient.Transport = orig })

	Config.Alarm.Enabled = true
	Config.Alarm.SMTP.Enabled = false
	Config.Alarm.Webhook_urls = []string{"https://chat.googleapis.com/v1/spaces/X/messages?key=k&token=t"}

	if !AlarmWithResult("[lbPolicy - lb1] [:yellow_circle:] Role of db1 changed to **leader**", "ops", "lb", false) {
		t.Fatal("Google Chat delivery not reported as successful")
	}
	if gotQuery != "key=k&token=t" {
		t.Errorf("query = %q, stream/topic must not be appended", gotQuery)
	}
	if want := "[lbPolicy - lb1] [🟡] Role of db1 changed to *leader*"; gotText != want {
		t.Errorf("text = %q, want %q", gotText, want)
	}
}
