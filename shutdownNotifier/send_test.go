package shutdownNotifier

import (
	"sync/atomic"
	"testing"
	"time"

	"github.com/monobilisim/monokit/common"
)

// fakeDeliver replaces the webhook call with fn and makes retries quick.
func fakeDeliver(t *testing.T, fn func(msg string) bool) {
	t.Helper()
	origDeliver, origRetry, origEnabled := deliver, firstRetry, common.Config.Alarm.Enabled
	t.Cleanup(func() { deliver, firstRetry, common.Config.Alarm.Enabled = origDeliver, origRetry, origEnabled })

	deliver = fn
	firstRetry = 10 * time.Millisecond
	common.Config.Alarm.Enabled = true
}

func TestSendRetriesUntilDelivered(t *testing.T) {
	var calls atomic.Int32
	// The network is not up yet for the first two attempts.
	fakeDeliver(t, func(string) bool { return calls.Add(1) > 2 })

	if !send("poweron", "up", 5*time.Second, make(chan struct{})) {
		t.Fatal("send reported failure, want delivery on the third attempt")
	}
	if got := calls.Load(); got != 3 {
		t.Errorf("deliver called %d times, want 3", got)
	}
}

func TestSendGivesUpWhenWebhookHangs(t *testing.T) {
	release := make(chan struct{})
	defer close(release)
	fakeDeliver(t, func(string) bool { <-release; return true })

	start := time.Now()
	if send("poweroff", "down", 200*time.Millisecond, make(chan struct{})) {
		t.Fatal("send reported delivery to a webhook that never answered")
	}
	if took := time.Since(start); took > 2*time.Second {
		t.Errorf("send took %v, want it to give up after its 200ms window", took)
	}
}

func TestSendGivesUpAfterWindow(t *testing.T) {
	var calls atomic.Int32
	fakeDeliver(t, func(string) bool { calls.Add(1); return false })

	start := time.Now()
	if send("poweron", "up", 300*time.Millisecond, make(chan struct{})) {
		t.Fatal("send reported delivery to a failing webhook")
	}
	if took := time.Since(start); took > 2*time.Second {
		t.Errorf("send took %v, want it to give up after its 300ms window", took)
	}
	if calls.Load() < 2 {
		t.Errorf("deliver called %d times, want retries within the window", calls.Load())
	}
}

func TestSendStopsWhenStopped(t *testing.T) {
	fakeDeliver(t, func(string) bool { return false })

	stop := make(chan struct{})
	time.AfterFunc(100*time.Millisecond, func() { close(stop) })
	start := time.Now()
	if send("poweron", "up", time.Minute, stop) {
		t.Fatal("send reported delivery to a failing webhook")
	}
	if took := time.Since(start); took > 2*time.Second {
		t.Errorf("send took %v after stop, want it to return promptly", took)
	}
}

func TestSendSkipsWhenAlarmsDisabled(t *testing.T) {
	var calls atomic.Int32
	fakeDeliver(t, func(string) bool { calls.Add(1); return true })
	common.Config.Alarm.Enabled = false

	if send("poweron", "up", time.Second, make(chan struct{})) {
		t.Fatal("send reported delivery with alarms disabled")
	}
	if calls.Load() != 0 {
		t.Error("deliver called with alarms disabled")
	}
}
