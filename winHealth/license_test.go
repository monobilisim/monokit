package winHealth

import (
	"strings"
	"testing"
	"time"
)

func TestLicenseFromProductsAndEvaluate(t *testing.T) {
	filetimeZero := time.Date(1601, 1, 1, 0, 0, 0, 0, time.UTC)
	evalFuture := time.Date(2027, 6, 15, 0, 0, 0, 0, time.UTC)

	tests := []struct {
		name            string
		products        []SoftwareLicensingProduct
		limit           int
		alertUnlicensed bool
		wantStatus      string
		wantEval        bool
		wantRemaining   string
		wantDays        int
		wantAction      string // "up", "down", "none"
		wantAlarmSubstr string
		wantIssueSubstr string
	}{
		{
			name: "permanent licensed",
			products: []SoftwareLicensingProduct{{
				Name:                 "Windows(R), ServerStandard edition",
				Description:          "Windows(R) Operating System, VOLUME_MAK channel",
				LicenseStatus:        1,
				ProductKeyChannel:    "Volume:MAK",
				GracePeriodRemaining: 0,
				EvaluationEndDate:    filetimeZero,
			}},
			limit:           30,
			wantStatus:      "Licensed",
			wantEval:        false,
			wantRemaining:   "Permanent",
			wantDays:        -1,
			wantAction:      "up",
			wantIssueSubstr: "Kalıcı",
		},
		{
			name: "active KMS grace 120 days",
			products: []SoftwareLicensingProduct{{
				Name:                 "Windows(R), ServerStandard edition",
				Description:          "Windows(R) Operating System, VOLUME_KMSCLIENT channel",
				LicenseStatus:        1,
				ProductKeyChannel:    "Volume:GVLK",
				GracePeriodRemaining: 120 * 24 * 60,
				EvaluationEndDate:    filetimeZero,
			}},
			limit:           30,
			wantStatus:      "Licensed",
			wantEval:        false,
			wantRemaining:   "120 days",
			wantDays:        120,
			wantAction:      "up",
			wantIssueSubstr: "120 gün",
		},
		{
			name: "active KMS grace 10 days below limit",
			products: []SoftwareLicensingProduct{{
				Name:                 "Windows(R), ServerStandard edition",
				Description:          "Windows(R) Operating System, VOLUME_KMSCLIENT channel",
				LicenseStatus:        1,
				ProductKeyChannel:    "Volume:GVLK",
				GracePeriodRemaining: 10 * 24 * 60,
				EvaluationEndDate:    filetimeZero,
			}},
			limit:           30,
			wantStatus:      "Licensed",
			wantEval:        false,
			wantRemaining:   "10 days",
			wantDays:        10,
			wantAction:      "down",
			wantIssueSubstr: "10 gün",
		},
		{
			name: "OOB grace 12 hours",
			products: []SoftwareLicensingProduct{{
				Name:                 "Windows(R), ServerStandard edition",
				Description:          "Windows(R) Operating System, RETAIL channel",
				LicenseStatus:        2,
				ProductKeyChannel:    "Retail",
				GracePeriodRemaining: 12 * 60,
				EvaluationEndDate:    filetimeZero,
			}},
			limit:           30,
			wantStatus:      "OOB Grace",
			wantEval:        false,
			wantRemaining:   "12 hours",
			wantDays:        0,
			wantAction:      "down",
			wantIssueSubstr: "12 saat",
		},
		{
			name: "non-eval notification with 12 hours grace still alarms",
			products: []SoftwareLicensingProduct{{
				Name:                 "Windows(R), ServerStandard edition",
				Description:          "Windows(R) Operating System, VOLUME_KMSCLIENT channel",
				LicenseStatus:        5,
				LicenseStatusReason:  0xC004F056,
				ProductKeyChannel:    "Volume:GVLK",
				GracePeriodRemaining: 12 * 60,
				EvaluationEndDate:    filetimeZero,
			}},
			limit:           30,
			alertUnlicensed: false,
			wantStatus:      "Notification",
			wantEval:        false,
			wantRemaining:   "12 hours",
			wantDays:        0,
			wantAction:      "down",
			wantIssueSubstr: "12 saat",
		},
		{
			name: "non-eval notification with 30 minutes grace shows less than 1 hour",
			products: []SoftwareLicensingProduct{{
				Name:                 "Windows(R), ServerStandard edition",
				Description:          "Windows(R) Operating System, VOLUME_KMSCLIENT channel",
				LicenseStatus:        5,
				LicenseStatusReason:  0xC004F056,
				ProductKeyChannel:    "Volume:GVLK",
				GracePeriodRemaining: 30,
				EvaluationEndDate:    filetimeZero,
			}},
			limit:           30,
			alertUnlicensed: false,
			wantStatus:      "Notification",
			wantEval:        false,
			wantRemaining:   "< 1 hour",
			wantDays:        0,
			wantAction:      "down",
			wantIssueSubstr: "1 saatten az",
		},
		{
			name: "expired evaluation TIMEBASED_EVAL 0xC004FC07",
			products: []SoftwareLicensingProduct{{
				Name:                 "Windows(R), ServerStandardEval edition",
				Description:          "Windows(R) Operating System, TIMEBASED_EVAL channel",
				LicenseStatus:        5,
				LicenseStatusReason:  0xC004FC07,
				ProductKeyChannel:    "Volume:GVLK",
				GracePeriodRemaining: 0,
				EvaluationEndDate:    filetimeZero,
			}},
			limit:           30,
			wantStatus:      "Notification",
			wantEval:        true,
			wantRemaining:   "Expired/Invalid",
			wantDays:        0,
			wantAction:      "down",
			wantAlarmSubstr: "hourly shutdown risk",
			wantIssueSubstr: "saatlik otomatik kapanma",
		},
		{
			name: "expired evaluation with negative limit still alarms",
			products: []SoftwareLicensingProduct{{
				Name:                 "Windows(R), ServerStandardEval edition",
				Description:          "Windows(R) Operating System, TIMEBASED_EVAL channel",
				LicenseStatus:        5,
				LicenseStatusReason:  0xC004FC07,
				ProductKeyChannel:    "Volume:GVLK",
				GracePeriodRemaining: 0,
				EvaluationEndDate:    filetimeZero,
			}},
			limit:           -1,
			wantStatus:      "Notification",
			wantEval:        true,
			wantRemaining:   "Expired/Invalid",
			wantDays:        0,
			wantAction:      "down",
			wantAlarmSubstr: "hourly shutdown risk",
			wantIssueSubstr: "saatlik otomatik kapanma",
		},
		{
			name: "evaluation detected by EvaluationEndDate",
			products: []SoftwareLicensingProduct{{
				Name:                 "Windows(R), ServerStandard edition",
				Description:          "Windows(R) Operating System",
				LicenseStatus:        5,
				LicenseStatusReason:  0xC004F056,
				ProductKeyChannel:    "Retail",
				GracePeriodRemaining: 0,
				EvaluationEndDate:    evalFuture,
			}},
			limit:           30,
			wantStatus:      "Notification",
			wantEval:        true,
			wantRemaining:   "Expired/Invalid",
			wantDays:        0,
			wantAction:      "down",
			wantIssueSubstr: "saatlik otomatik kapanma",
		},
		{
			name: "multiple unlicensed prefers evaluation over non-eval",
			products: []SoftwareLicensingProduct{
				{
					Name:                 "Windows(R), ServerStandard edition",
					Description:          "Windows(R) Operating System, VOLUME_KMSCLIENT channel",
					LicenseStatus:        5,
					LicenseStatusReason:  0xC004F056,
					ProductKeyChannel:    "Volume:GVLK",
					GracePeriodRemaining: 0,
					EvaluationEndDate:    filetimeZero,
				},
				{
					Name:                 "Windows(R), ServerStandardEval edition",
					Description:          "Windows(R) Operating System, TIMEBASED_EVAL channel",
					LicenseStatus:        5,
					LicenseStatusReason:  0xC004FC07,
					ProductKeyChannel:    "Volume:GVLK",
					GracePeriodRemaining: 0,
					EvaluationEndDate:    filetimeZero,
				},
			},
			limit:           30,
			alertUnlicensed: false,
			wantStatus:      "Notification",
			wantEval:        true,
			wantRemaining:   "Expired/Invalid",
			wantDays:        0,
			wantAction:      "down",
			wantIssueSubstr: "saatlik otomatik kapanma",
		},
		{
			name: "multiple licensed prefers permanent over graced",
			products: []SoftwareLicensingProduct{
				{
					Name:                 "Windows(R), ServerStandard edition",
					Description:          "Windows(R) Operating System, VOLUME_KMSCLIENT channel",
					LicenseStatus:        1,
					ProductKeyChannel:    "Volume:GVLK",
					GracePeriodRemaining: 30 * 24 * 60,
					EvaluationEndDate:    filetimeZero,
				},
				{
					Name:                 "Windows(R), ServerStandard edition",
					Description:          "Windows(R) Operating System, VOLUME_MAK channel",
					LicenseStatus:        1,
					ProductKeyChannel:    "Volume:MAK",
					GracePeriodRemaining: 0,
					EvaluationEndDate:    filetimeZero,
				},
			},
			limit:           30,
			wantStatus:      "Licensed",
			wantEval:        false,
			wantRemaining:   "Permanent",
			wantDays:        -1,
			wantAction:      "up",
			wantIssueSubstr: "Kalıcı",
		},
		{
			name: "arnavutkoytipmerkezi-bizmed KMSCLIENT notification default no alarm",
			products: []SoftwareLicensingProduct{{
				Name:                 "Windows(R), ServerStandard edition",
				Description:          "Windows(R) Operating System, VOLUME_KMSCLIENT channel",
				LicenseStatus:        5,
				LicenseStatusReason:  0xC004F056,
				ProductKeyChannel:    "Volume:GVLK",
				GracePeriodRemaining: 0,
				EvaluationEndDate:    filetimeZero,
			}},
			limit:           30,
			alertUnlicensed: false,
			wantStatus:      "Notification",
			wantEval:        false,
			wantRemaining:   "Unactivated",
			wantDays:        0,
			wantAction:      "up",
			wantIssueSubstr: "otomatik kapanma riski yok",
		},
		{
			name: "arnavutkoytipmerkezi-bizmed KMSCLIENT notification alert enabled",
			products: []SoftwareLicensingProduct{{
				Name:                 "Windows(R), ServerStandard edition",
				Description:          "Windows(R) Operating System, VOLUME_KMSCLIENT channel",
				LicenseStatus:        5,
				LicenseStatusReason:  0xC004F056,
				ProductKeyChannel:    "Volume:GVLK",
				GracePeriodRemaining: 0,
				EvaluationEndDate:    filetimeZero,
			}},
			limit:           30,
			alertUnlicensed: true,
			wantStatus:      "Notification",
			wantEval:        false,
			wantRemaining:   "Unactivated",
			wantDays:        0,
			wantAction:      "down",
			wantAlarmSubstr: "Windows is unactivated",
			wantIssueSubstr: "Aktivasyonsuz",
		},
		{
			name: "deltahospital-bizmed-web retail notification default no alarm",
			products: []SoftwareLicensingProduct{{
				Name:                 "Windows(R), Professional edition",
				Description:          "Windows(R) Operating System, RETAIL channel",
				LicenseStatus:        5,
				LicenseStatusReason:  0xC004F034,
				ProductKeyChannel:    "Retail",
				GracePeriodRemaining: 0,
				EvaluationEndDate:    filetimeZero,
			}},
			limit:           30,
			alertUnlicensed: false,
			wantStatus:      "Notification",
			wantEval:        false,
			wantRemaining:   "Unactivated",
			wantDays:        0,
			wantAction:      "up",
			wantIssueSubstr: "otomatik kapanma riski yok",
		},
		{
			name: "unknown status code is skipped with no calls",
			products: []SoftwareLicensingProduct{{
				Name:                 "Windows(R), ServerStandard edition",
				Description:          "Windows(R) Operating System",
				LicenseStatus:        7,
				GracePeriodRemaining: 0,
				EvaluationEndDate:    filetimeZero,
			}},
			limit:         30,
			wantStatus:    "Unknown (7)",
			wantEval:      false,
			wantRemaining: "Unactivated",
			wantDays:      0,
			wantAction:    "none",
		},
		{
			name:          "empty WMI result stays unknown with no calls",
			products:      nil,
			limit:         30,
			wantStatus:    "Unknown",
			wantEval:      false,
			wantRemaining: "",
			wantDays:      -1,
			wantAction:    "none",
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			info := licenseFromProducts(tc.products)
			if info.Status != tc.wantStatus {
				t.Fatalf("Status = %q, want %q", info.Status, tc.wantStatus)
			}
			if info.IsEvaluation != tc.wantEval {
				t.Fatalf("IsEvaluation = %v, want %v", info.IsEvaluation, tc.wantEval)
			}
			if info.Remaining != tc.wantRemaining {
				t.Fatalf("Remaining = %q, want %q", info.Remaining, tc.wantRemaining)
			}
			if info.RemainingDays != tc.wantDays {
				t.Fatalf("RemainingDays = %d, want %d", info.RemainingDays, tc.wantDays)
			}

			alarms := newFakeAlarms()
			issues := &fakeIssues{}
			licenseAlarms{
				identifier:      "host1",
				limit:           tc.limit,
				alertUnlicensed: tc.alertUnlicensed,
				alarms:          alarms,
				issues:          issues,
			}.evaluate(info)

			downs := alarms.downs("license")
			ups := alarms.ups("license")
			switch tc.wantAction {
			case "none":
				if len(alarms.calls) != 0 || len(issues.calls) != 0 {
					t.Fatalf("expected no calls, got alarms=%v issues=%v", alarms.calls, issues.calls)
				}
			case "up":
				if len(downs) != 0 || len(ups) != 1 {
					t.Fatalf("expected 1 up and 0 downs, got ups=%d downs=%d", len(ups), len(downs))
				}
				ic := issues.last("up", "license")
				if !strings.Contains(ic.Body, tc.wantIssueSubstr) {
					t.Fatalf("issue up body %q does not contain %q", ic.Body, tc.wantIssueSubstr)
				}
			case "down":
				if len(downs) != 1 || len(ups) != 0 {
					t.Fatalf("expected 1 down and 0 ups, got downs=%d ups=%d", len(downs), len(ups))
				}
				if tc.wantAlarmSubstr != "" && !strings.Contains(downs[0].Message, tc.wantAlarmSubstr) {
					t.Fatalf("alarm down message %q does not contain %q", downs[0].Message, tc.wantAlarmSubstr)
				}
				ic := issues.last("down", "license")
				if !strings.Contains(ic.Body, tc.wantIssueSubstr) {
					t.Fatalf("issue down body %q does not contain %q", ic.Body, tc.wantIssueSubstr)
				}
			}
		})
	}
}

func TestLicenseEvaluateSkipsNA(t *testing.T) {
	alarms := newFakeAlarms()
	issues := &fakeIssues{}
	licenseAlarms{
		identifier: "host1",
		limit:      30,
		alarms:     alarms,
		issues:     issues,
	}.evaluate(LicenseInfo{
		Status:        "N/A",
		Description:   "Not supported on this OS",
		RemainingDays: -1,
	})
	if len(alarms.calls) != 0 || len(issues.calls) != 0 {
		t.Fatalf("expected no calls for N/A, got alarms=%v issues=%v", alarms.calls, issues.calls)
	}
}
