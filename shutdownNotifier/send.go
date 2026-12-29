package shutdownNotifier

import (
	"time"

	"github.com/monobilisim/monokit/common"
	"github.com/rs/zerolog/log"
)

// firstRetry is the wait after the first failed attempt; it doubles up to a
// minute. deliver makes one attempt. Vars so tests can replace them.
var (
	firstRetry = 2 * time.Second
	deliver    = func(msg string) bool { return common.AlarmWithResult(msg, "", "", false) }
)

// send delivers msg, retrying failed attempts until window has passed or stop
// is closed, and reports whether it was delivered. An attempt still running
// when the window closes is abandoned: a webhook that does not answer must not
// hold up a shutdown.
func send(kind, msg string, window time.Duration, stop <-chan struct{}) bool {
	if !common.Config.Alarm.Enabled {
		return false
	}
	deadline := time.After(window)
	backoff := firstRetry
	for attempt := 1; ; attempt++ {
		result := make(chan bool, 1)
		try := deliver
		go func() { result <- try(msg) }()
		select {
		case ok := <-result:
			if ok {
				log.Info().Str("notice", kind).Int("attempt", attempt).Msg("Shutdown notifier alarm sent")
				return true
			}
		case <-deadline:
			log.Error().Str("notice", kind).Int("attempt", attempt).Dur("window", window).Msg("Shutdown notifier alarm timed out")
			return false
		case <-stop:
			return false
		}
		select {
		case <-time.After(backoff):
		case <-deadline:
			log.Error().Str("notice", kind).Int("attempts", attempt).Dur("window", window).Msg("Could not send shutdown notifier alarm")
			return false
		case <-stop:
			return false
		}
		backoff = min(backoff*2, time.Minute)
	}
}
