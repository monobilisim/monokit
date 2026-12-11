package common

import (
	"bytes"
	"crypto/tls"
	"encoding/json"
	"fmt"
	"io"
	"mime/quotedprintable"
	"net/http"
	"net/mail"
	"net/smtp"
	"regexp"
	"strings"
	"time"

	"github.com/monobilisim/monokit/common/healthdb"
	"github.com/rs/zerolog/log"
	"github.com/spf13/cobra"
)

var TmpDir = "/tmp/mono/"
var ScriptName string

var alarmEmailEmojiReplacer = strings.NewReplacer(
	":check:", "✅",
	":green_circle:", "🟢",
	":info:", "ℹ️",
	":red_circle:", "🔴",
	":warning:", "⚠️",
	":yellow_circle:", "🟡",
	":switch:", "🔀",
)

var AlarmCmd = &cobra.Command{
	Use:   "alarm",
	Short: "Alarm utilities",
}

var AlarmCheckUpCmd = &cobra.Command{
	Use:   "up",
	Short: "Send alarm of service being up if it was down",
	Run: func(cmd *cobra.Command, args []string) {
		Init()
		service, _ := cmd.Flags().GetString("service")
		message, _ := cmd.Flags().GetString("message")
		ScriptName, _ = cmd.Flags().GetString("scriptName")
		noInterval, _ := cmd.Flags().GetBool("noInterval")
		AlarmCheckUp(service, message, noInterval)
	},
}

var AlarmCheckDownCmd = &cobra.Command{
	Use:   "down",
	Short: "Send alarm of service being down if it was up",
	Run: func(cmd *cobra.Command, args []string) {
		Init()
		service, _ := cmd.Flags().GetString("service")
		message, _ := cmd.Flags().GetString("message")
		ScriptName, _ = cmd.Flags().GetString("scriptName")
		noInterval, _ := cmd.Flags().GetBool("noInterval")
		AlarmCheckDown(service, message, noInterval, "", "")
	},
}

var AlarmSendCmd = &cobra.Command{
	Use:   "send",
	Short: "Send a plain alarm",
	Run: func(cmd *cobra.Command, args []string) {
		Init()
		message, _ := cmd.Flags().GetString("message")

		customStream, _ := cmd.Flags().GetString("stream")
		customTopic, _ := cmd.Flags().GetString("topic")
		Alarm(message, customStream, customTopic, false)
	},
}

func alarmKey(service string) string {
	return strings.Replace(service, "/", "-", -1)
}

func AlarmCheckUp(service string, message string, noInterval bool) {
	AlarmCheckUpWithInterval(service, message, noInterval, 0)
}

func AlarmCheckUpWithInterval(service string, message string, noInterval bool, upInterval float64) {
	AlarmCheckUpAsWithInterval(Config.Identifier, service, message, noInterval, upInterval)
}

// AlarmCheckUpAsWithInterval is AlarmCheckUpWithInterval with the message labelled
// "[ScriptName - identifier]" instead of this host's Config.Identifier. Use it for
// alarms about a shared resource (e.g. a whole Kubernetes cluster) so the label names
// the resource rather than whichever host happened to report it.
func AlarmCheckUpAsWithInterval(identifier string, service string, message string, noInterval bool, upInterval float64) {
	startTime := time.Now()
	log.Debug().Str("component", "alarm").Str("action", "check_up").Str("service", service).Str("message", message).Bool("noInterval", noInterval).Float64("upInterval", upInterval).Msg("Starting alarm check up process")

	key := alarmKey(service)
	messageFinal := "[" + ScriptName + " - " + identifier + "] [:check:] " + message

	// Load state from SQLite
	jsonStr, _, _, found, err := healthdb.GetJSON("alarm", key)
	if err != nil || !found {
		log.Debug().Str("component", "alarm").Str("action", "check_up").Str("service", service).Msg("No alarm state found, no alarm needed")
		return
	}
	var j ServiceFile
	if err := json.Unmarshal([]byte(jsonStr), &j); err != nil {
		log.Error().Err(err).Str("component", "alarm").Str("action", "json_parse").Str("key", key).Msg("Error parsing alarm state JSON")
		return
	}

	// Already in recovery window: check if interval has passed
	if j.RecoveryDate != "" && !noInterval {
		recoveryParsed, err := time.Parse("2006-01-02 15:04:05 -0700", j.RecoveryDate)
		if err != nil {
			log.Error().Err(err).Str("component", "alarm").Str("action", "recovery_date_parse").Str("date_string", j.RecoveryDate).Msg("Error parsing recovery date")
		} else if time.Since(recoveryParsed).Minutes() >= upInterval {
			log.Debug().Str("component", "alarm").Str("action", "send_up_alarm").Str("service", service).Msg("Recovery interval reached, sending recovery alarm")
			if AlarmWithResult(messageFinal, "", "", false) {
				_ = healthdb.Delete("alarm", key)
			}
		} else {
			log.Debug().Str("component", "alarm").Str("action", "recovery_wait").Str("service", service).Float64("upInterval", upInterval).Msg("Service up but recovery interval not yet reached")
		}
		return
	}

	if !j.Locked && !noInterval {
		log.Debug().Str("component", "alarm").Str("action", "cleanup").Str("service", service).Bool("was_locked", j.Locked).Msg("Service state not locked, clearing state")
		_ = healthdb.Delete("alarm", key)
		return
	}

	if upInterval == 0 || noInterval {
		log.Debug().Str("component", "alarm").Str("action", "send_up_alarm").Str("service", service).Str("message", messageFinal).Bool("was_locked", j.Locked).Bool("no_interval", noInterval).Dur("processing_time", time.Since(startTime)).Msg("Sending service recovery alarm")
		if AlarmWithResult(messageFinal, "", "", false) {
			_ = healthdb.Delete("alarm", key)
		}
		return
	}

	// Start recovery timer
	j.RecoveryDate = time.Now().Format("2006-01-02 15:04:05 -0700")
	data, _ := json.Marshal(j)
	_ = healthdb.PutJSON("alarm", key, string(data), nil, time.Now())
	log.Debug().Str("component", "alarm").Str("action", "recovery_timer_start").Str("service", service).Float64("upInterval", upInterval).Dur("processing_time", time.Since(startTime)).Msg("Recovery timer started, deferring recovery alarm")
}

type ServiceFile struct {
	Date         string `json:"date"`
	Locked       bool   `json:"locked"`
	RecoveryDate string `json:"recovery_date,omitempty"`
}

func AlarmCheckDown(service string, message string, noInterval bool, customStream string, customTopic string) {
	AlarmCheckDownWithInterval(service, message, noInterval, customStream, customTopic, Config.Alarm.Interval)
}

func AlarmCheckDownWithInterval(service string, message string, noInterval bool, customStream string, customTopic string, interval float64) {
	AlarmCheckDownAsWithInterval(Config.Identifier, service, message, noInterval, customStream, customTopic, interval)
}

// AlarmCheckDownAsWithInterval is AlarmCheckDownWithInterval with the message labelled
// "[ScriptName - identifier]" instead of this host's Config.Identifier. See
// AlarmCheckUpAsWithInterval.
func AlarmCheckDownAsWithInterval(identifier string, service string, message string, noInterval bool, customStream string, customTopic string, interval float64) {
	startTime := time.Now()
	log.Debug().Str("component", "alarm").Str("action", "check_down").Str("service", service).Str("message", message).Bool("noInterval", noInterval).Str("customStream", customStream).Str("customTopic", customTopic).Float64("interval", interval).Msg("Starting alarm check down process")

	key := alarmKey(service)
	currentDate := time.Now().Format("2006-01-02 15:04:05 -0700")
	messageFinal := "[" + ScriptName + " - " + identifier + "] [:red_circle:] " + message

	// Try to load existing state from SQLite
	jsonStr, _, _, found, _ := healthdb.GetJSON("alarm", key)
	if found && !noInterval {
		var j ServiceFile
		if err := json.Unmarshal([]byte(jsonStr), &j); err != nil {
			log.Error().Err(err).Str("component", "alarm").Str("action", "json_parse").Str("key", key).Msg("Error parsing alarm state JSON")
			return
		}

		// Already locked => do nothing, but cancel any pending recovery timer
		oldDateParsed, err := time.Parse("2006-01-02 15:04:05 -0700", j.Date)
		if err != nil {
			log.Error().Err(err).Str("component", "alarm").Str("action", "date_parse").Str("date_string", j.Date).Msg("Error parsing alarm state date")
		}
		elapsed := time.Since(oldDateParsed)

		if j.RecoveryDate != "" {
			j.RecoveryDate = ""
			data, _ := json.Marshal(j)
			_ = healthdb.PutJSON("alarm", key, string(data), nil, time.Now())
			log.Debug().Str("component", "alarm").Str("action", "check_down").Str("service", service).Msg("Service relapsed during recovery window, recovery alarm cancelled")
			return
		}

		if interval == 0 {
			if j.Locked && oldDateParsed.Format("2006-01-02") == time.Now().Format("2006-01-02") {
				return
			}
			log.Debug().Str("component", "alarm").Str("action", "daily_alarm").Str("service", service).Str("old_date", oldDateParsed.Format("2006-01-02")).Str("current_date", time.Now().Format("2006-01-02")).Msg("Sending daily alarm for service down")
			saveAlarmState(key, currentDate, AlarmWithResult(messageFinal, customStream, customTopic, false))
			return
		}

		repeatHours := Config.Alarm.Repeat_hours
		if j.Locked && (repeatHours <= 0 || elapsed.Hours() <= repeatHours) {
			log.Debug().Str("component", "alarm").Str("action", "check_down").Str("service", service).Bool("is_locked", j.Locked).Str("lock_date", j.Date).Float64("repeat_hours", repeatHours).Msg("Locked alarm not due for a repeat, skipping alarm")
			return
		}

		if !j.Locked && elapsed.Minutes() < interval {
			log.Debug().Str("component", "alarm").Str("action", "interval_check").Str("service", service).Float64("minutes_since", elapsed.Minutes()).Float64("interval_minutes", interval).Msg("Service down but interval not reached yet")
			return
		}

		if j.Locked {
			log.Debug().Str("component", "alarm").Str("action", "repeat_alarm").Str("service", service).Float64("hours_since", elapsed.Hours()).Float64("repeat_hours", repeatHours).Msg("Sending repeat alarm for service still down")
		} else {
			log.Debug().Str("component", "alarm").Str("action", "interval_alarm").Str("service", service).Float64("minutes_since", elapsed.Minutes()).Float64("interval_minutes", interval).Msg("Sending interval-based alarm for service down")
		}
		saveAlarmState(key, currentDate, AlarmWithResult(messageFinal, customStream, customTopic, false))
		return
	}

	// No existing state: create initial unlocked record
	saveAlarmState(key, currentDate, false)

	if interval == 0 || noInterval {
		log.Debug().Str("component", "alarm").Str("action", "immediate_alarm").Str("service", service).Float64("interval", interval).Bool("no_interval", noInterval).Dur("processing_time", time.Since(startTime)).Msg("Sending immediate alarm for service down")
		saveAlarmState(key, currentDate, AlarmWithResult(messageFinal, customStream, customTopic, false))
	} else {
		log.Debug().Str("component", "alarm").Str("action", "defer_alarm").Str("service", service).Float64("interval_minutes", interval).Msg("Service down alarm deferred due to interval setting")
	}
}

// ClearAlarmState forgets any down/recovery state kept for service without sending
// anything. It is for hosts that are no longer responsible for an alarm another host
// now reports, so their stale state cannot fire a spurious recovery later. It only
// writes when state exists, so calling it on every run is cheap.
func ClearAlarmState(service string) {
	key := alarmKey(service)
	if _, _, _, found, err := healthdb.GetJSON("alarm", key); err == nil && found {
		_ = healthdb.Delete("alarm", key)
	}
}

// AlarmLocked reports whether a down alarm for service has been delivered and
// not yet recovered. Callers use it to keep one alarm of a multi-level check
// (e.g. warn/critical) active instead of announcing every level change.
func AlarmLocked(service string) bool {
	raw, _, _, found, err := healthdb.GetJSON("alarm", alarmKey(service))
	if err != nil || !found {
		return false
	}
	var j ServiceFile
	if err := json.Unmarshal([]byte(raw), &j); err != nil {
		return false
	}
	return j.Locked
}

// saveAlarmState locks the alarm only when a channel actually accepted the message,
// so an undelivered alarm is retried on the next run instead of being lost.
func saveAlarmState(key string, date string, delivered bool) {
	data, _ := json.Marshal(&ServiceFile{Date: date, Locked: delivered})
	_ = healthdb.PutJSON("alarm", key, string(data), nil, time.Now())
}

type ResponseData struct {
	Result string `json:"result"`
	Msg    string `json:"msg"`
	Code   string `json:"code"`
}

func formatAlarmEmailMessage(message string) string {
	return alarmEmailEmojiReplacer.Replace(message)
}

func sendAlarmEmail(message string) error {
	smtpConfig := Config.Alarm.SMTP
	if !smtpConfig.Enabled {
		return nil
	}
	if smtpConfig.Host == "" {
		return fmt.Errorf("alarm.smtp.host is required")
	}
	if len(smtpConfig.To) == 0 {
		return fmt.Errorf("alarm.smtp.to must contain at least one recipient")
	}
	if smtpConfig.From == "" {
		return fmt.Errorf("alarm.smtp.from is required")
	}

	fromAddress, err := mail.ParseAddress(smtpConfig.From)
	if err != nil {
		return fmt.Errorf("invalid alarm.smtp.from: %w", err)
	}

	recipients := make([]string, 0, len(smtpConfig.To))
	for _, recipient := range smtpConfig.To {
		address, err := mail.ParseAddress(recipient)
		if err != nil {
			return fmt.Errorf("invalid alarm.smtp.to recipient %q: %w", recipient, err)
		}
		recipients = append(recipients, address.Address)
	}

	subject := smtpConfig.Subject
	if subject == "" {
		subject = "Monokit Alarm"
	}

	var emailBody bytes.Buffer
	writer := quotedprintable.NewWriter(&emailBody)
	formattedMessage := formatAlarmEmailMessage(message)
	if _, err := writer.Write([]byte(formattedMessage)); err != nil {
		return fmt.Errorf("failed to encode email body: %w", err)
	}
	if err := writer.Close(); err != nil {
		return fmt.Errorf("failed to finalize email body: %w", err)
	}

	messageData := strings.Join([]string{
		fmt.Sprintf("From: %s", fromAddress.String()),
		fmt.Sprintf("To: %s", strings.Join(recipients, ", ")),
		fmt.Sprintf("Subject: %s", subject),
		"MIME-Version: 1.0",
		"Content-Type: text/plain; charset=UTF-8",
		"Content-Transfer-Encoding: quoted-printable",
		"",
		emailBody.String(),
	}, "\r\n")

	serverAddr := fmt.Sprintf("%s:%d", smtpConfig.Host, smtpConfig.Port)
	client, err := smtp.Dial(serverAddr)
	if err != nil {
		return fmt.Errorf("failed to connect to SMTP server: %w", err)
	}
	defer client.Close()

	if smtpConfig.StartTLS {
		if ok, _ := client.Extension("STARTTLS"); !ok {
			return fmt.Errorf("SMTP server does not support STARTTLS")
		}
		tlsConfig := &tls.Config{ServerName: smtpConfig.Host, InsecureSkipVerify: smtpConfig.SkipVerify}
		if err := client.StartTLS(tlsConfig); err != nil {
			return fmt.Errorf("failed to start TLS: %w", err)
		}
	}

	if smtpConfig.Username != "" || smtpConfig.Password != "" {
		auth := smtp.PlainAuth("", smtpConfig.Username, smtpConfig.Password, smtpConfig.Host)
		if err := client.Auth(auth); err != nil {
			return fmt.Errorf("SMTP auth failed: %w", err)
		}
	}

	if err := client.Mail(fromAddress.Address); err != nil {
		return fmt.Errorf("SMTP MAIL FROM failed: %w", err)
	}
	for _, recipient := range recipients {
		if err := client.Rcpt(recipient); err != nil {
			return fmt.Errorf("SMTP RCPT TO failed for %s: %w", recipient, err)
		}
	}

	dataWriter, err := client.Data()
	if err != nil {
		return fmt.Errorf("SMTP DATA command failed: %w", err)
	}
	if _, err := dataWriter.Write([]byte(messageData)); err != nil {
		_ = dataWriter.Close()
		return fmt.Errorf("failed to write SMTP message: %w", err)
	}
	if err := dataWriter.Close(); err != nil {
		return fmt.Errorf("failed to finalize SMTP message: %w", err)
	}

	if err := client.Quit(); err != nil {
		return fmt.Errorf("SMTP QUIT failed: %w", err)
	}

	return nil
}

func isTeamsWebhookURL(u string) bool {
	return strings.Contains(u, "webhook.office.com") ||
		strings.Contains(u, "logic.azure.com") ||
		strings.Contains(u, "powerplatform.com") ||
		strings.Contains(u, "powerautomate.com")
}

func isGoogleChatWebhookURL(u string) bool {
	return strings.Contains(u, "chat.googleapis.com")
}

// buildGoogleChatPayload turns Zulip-style markup into Google Chat text: emoji
// shortcodes become Unicode and "**bold**" becomes Chat's "*bold*".
func buildGoogleChatPayload(m string) ([]byte, error) {
	text := strings.ReplaceAll(alarmEmailEmojiReplacer.Replace(m), "**", "*")
	return json.Marshal(map[string]string{"text": text})
}

func buildTeamsPayload(m string) ([]byte, error) {
	text := alarmEmailEmojiReplacer.Replace(m)
	payload := map[string]interface{}{
		"type": "message",
		"attachments": []map[string]interface{}{
			{
				"contentType": "application/vnd.microsoft.card.adaptive",
				"content": map[string]interface{}{
					"$schema": "http://adaptivecards.io/schemas/adaptive-card.json",
					"type":    "AdaptiveCard",
					"version": "1.2",
					"body": []map[string]interface{}{
						{
							"type": "TextBlock",
							"text": text,
							"wrap": true,
						},
					},
				},
			},
		},
	}
	return json.Marshal(payload)
}

func Alarm(m string, customStream string, customTopic string, onlyFirstWebhook bool) {
	AlarmWithResult(m, customStream, customTopic, onlyFirstWebhook)
}

// AlarmWithResult sends the alarm and reports whether at least one channel accepted it.
func AlarmWithResult(m string, customStream string, customTopic string, onlyFirstWebhook bool) bool {
	startTime := time.Now()

	if !Config.Alarm.Enabled {
		log.Debug().
			Str("component", "alarm").
			Str("action", "send").
			Bool("enabled", Config.Alarm.Enabled).
			Msg("Alarm system disabled, skipping notification")
		return false
	}

	log.Debug().
		Str("component", "alarm").
		Str("action", "send").
		Str("message", m).
		Str("custom_stream", customStream).
		Str("custom_topic", customTopic).
		Bool("only_first_webhook", onlyFirstWebhook).
		Int("webhook_count", len(Config.Alarm.Webhook_urls)).
		Msg("Starting alarm notification")

	successCount := 0
	errorCount := 0

	for i, webhook_url := range Config.Alarm.Webhook_urls {
		webhookStartTime := time.Now()
		googleChat := isGoogleChatWebhookURL(webhook_url)

		// Google Chat rejects unknown query parameters, so stream/topic are Zulip-only.
		if customStream != "" && !googleChat {
			if strings.Contains(webhook_url, "&stream=") {
				re := regexp.MustCompile(`&stream=[^&]*`)
				webhook_url = re.ReplaceAllString(webhook_url, "&stream="+customStream)
			} else {
				webhook_url = webhook_url + "&stream=" + customStream
			}
		}

		if customTopic != "" && !googleChat {
			if strings.Contains(webhook_url, "&topic=") {
				re := regexp.MustCompile(`&topic=[^&]*`)
				webhook_url = re.ReplaceAllString(webhook_url, "&topic="+customTopic)
			} else {
				webhook_url = webhook_url + "&topic=" + customTopic
			}
		}

		var body []byte
		var err error
		if isTeamsWebhookURL(webhook_url) {
			body, err = buildTeamsPayload(m)
		} else if googleChat {
			body, err = buildGoogleChatPayload(m)
		} else {
			body, err = json.Marshal(map[string]string{"text": m})
		}
		if err != nil {
			log.Error().
				Err(err).
				Str("component", "alarm").
				Str("action", "marshal_payload").
				Str("webhook_url", webhook_url).
				Int("webhook_index", i).
				Msg("Failed to marshal alarm body")
			errorCount++
			continue
		}

		r, err := http.NewRequest("POST", webhook_url, bytes.NewBuffer(body))
		r.Header.Set("Content-Type", "application/json")

		if err != nil {
			log.Error().
				Err(err).
				Str("component", "alarm").
				Str("action", "create_request").
				Str("webhook_url", webhook_url).
				Int("webhook_index", i).
				Msg("Error creating HTTP request for alarm")
			errorCount++
			continue
		}

		res, err := http.DefaultClient.Do(r)

		if err != nil {
			log.Error().
				Err(err).
				Str("component", "alarm").
				Str("action", "send_request").
				Str("webhook_url", webhook_url).
				Int("webhook_index", i).
				Dur("request_duration", time.Since(webhookStartTime)).
				Msg("Error sending HTTP request for alarm")
			errorCount++
			continue
		}

		responseBody, err := io.ReadAll(res.Body)

		if err != nil {
			log.Error().
				Err(err).
				Str("component", "alarm").
				Str("action", "read_response").
				Str("webhook_url", webhook_url).
				Int("webhook_index", i).
				Int("status_code", res.StatusCode).
				Msg("Error reading alarm response body")
			res.Body.Close()
			errorCount++
			continue
		}

		if res.StatusCode >= 200 && res.StatusCode <= 299 {
			isSuccess := true

			// Attempt to parse it just in case it's an error returned with a 2xx status code
			var data ResponseData
			if err := json.Unmarshal(responseBody, &data); err == nil {
				if data.Result == "error" {
					isSuccess = false
					log.Error().
						Str("component", "alarm").
						Str("action", "webhook_error").
						Str("webhook_url", webhook_url).
						Int("webhook_index", i).
						Str("result", data.Result).
						Str("error_code", data.Code).
						Str("error_message", data.Msg).
						Str("request_json", string(body)).
						Int("status_code", res.StatusCode).
						Dur("request_duration", time.Since(webhookStartTime)).
						Msg("Webhook returned error for alarm despite 2xx status")
					errorCount++
				}
			}

			if isSuccess {
				log.Debug().
					Str("component", "alarm").
					Str("action", "webhook_success").
					Str("webhook_url", webhook_url).
					Int("webhook_index", i).
					Int("status_code", res.StatusCode).
					Dur("request_duration", time.Since(webhookStartTime)).
					Msg("Alarm sent successfully to webhook")
				successCount++
			}
		} else {
			var data ResponseData
			errorMsg := string(responseBody)

			// Try to parse the error message if it's JSON
			if err := json.Unmarshal(responseBody, &data); err == nil && data.Msg != "" {
				errorMsg = data.Msg
			} else if err == nil && data.Result != "" {
				errorMsg = data.Result
			}

			log.Error().
				Str("component", "alarm").
				Str("action", "webhook_error").
				Str("webhook_url", webhook_url).
				Int("webhook_index", i).
				Str("error_message", errorMsg).
				Str("request_json", string(body)).
				Int("status_code", res.StatusCode).
				Dur("request_duration", time.Since(webhookStartTime)).
				Msg("Webhook returned error for alarm")
			errorCount++
		}

		res.Body.Close()

		if onlyFirstWebhook {
			log.Debug().
				Str("component", "alarm").
				Str("action", "single_webhook").
				Int("webhook_index", i).
				Msg("Only first webhook requested, stopping after first attempt")
			break
		}
	}

	log.Debug().
		Str("component", "alarm").
		Str("action", "send_complete").
		Str("message", m).
		Int("success_count", successCount).
		Int("error_count", errorCount).
		Int("total_webhooks", len(Config.Alarm.Webhook_urls)).
		Dur("total_duration", time.Since(startTime)).
		Msg("Alarm notification process completed")

	smtpDelivered := false
	if Config.Alarm.SMTP.Enabled {
		emailStartTime := time.Now()
		if err := sendAlarmEmail(m); err != nil {
			log.Error().
				Err(err).
				Str("component", "alarm").
				Str("action", "smtp_error").
				Dur("request_duration", time.Since(emailStartTime)).
				Msg("Failed to send alarm email")
		} else {
			smtpDelivered = true
			log.Debug().
				Str("component", "alarm").
				Str("action", "smtp_success").
				Int("recipient_count", len(Config.Alarm.SMTP.To)).
				Dur("request_duration", time.Since(emailStartTime)).
				Msg("Alarm email sent successfully")
		}
	}

	return successCount > 0 || smtpDelivered
}
