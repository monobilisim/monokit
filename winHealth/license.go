package winHealth

import (
	"cmp"
	"fmt"
	"strings"
	"time"
)

const (
	windowsAppID            = "55c92734-d682-4d71-983e-d6ec3f16059f"
	reasonEvaluationExpired = uint32(0xC004FC07)
)

type SoftwareLicensingProduct struct {
	Name                 string
	Description          string
	LicenseStatus        uint32
	LicenseStatusReason  uint32
	ApplicationID        string
	ProductKeyChannel    string
	PartialProductKey    string
	GracePeriodRemaining uint32
	EvaluationEndDate    time.Time
}

func isEvaluationProduct(p SoftwareLicensingProduct) bool {
	if p.LicenseStatusReason == reasonEvaluationExpired {
		return true
	}
	if !p.EvaluationEndDate.IsZero() && p.EvaluationEndDate.Year() > 1601 {
		return true
	}
	if strings.Contains(strings.ToUpper(p.Description), "TIMEBASED_EVAL") {
		return true
	}
	if strings.Contains(strings.ToLower(p.Name), "eval") {
		return true
	}
	ch := strings.ToLower(p.ProductKeyChannel)
	return strings.Contains(ch, "eval") || strings.Contains(ch, "timebased")
}

func selectBestProduct(licenses []SoftwareLicensingProduct) SoftwareLicensingProduct {
	var licensed *SoftwareLicensingProduct
	var eval *SoftwareLicensingProduct
	var graced *SoftwareLicensingProduct

	for i := range licenses {
		lic := &licenses[i]
		if lic.LicenseStatus == 1 {
			if lic.GracePeriodRemaining == 0 {
				return *lic
			}
			if licensed == nil || lic.GracePeriodRemaining > licensed.GracePeriodRemaining {
				licensed = lic
			}
			continue
		}
		if eval == nil && isEvaluationProduct(*lic) {
			eval = lic
		} else if graced == nil && lic.GracePeriodRemaining > 0 {
			graced = lic
		}
	}

	if licensed != nil {
		return *licensed
	}
	if eval != nil {
		return *eval
	}
	if graced != nil {
		return *graced
	}
	return licenses[0]
}

func licenseFromProducts(licenses []SoftwareLicensingProduct) LicenseInfo {
	if len(licenses) == 0 {
		return LicenseInfo{
			Status:        "Unknown",
			Description:   "No active Windows license found",
			IsLicensed:    false,
			RemainingDays: -1,
		}
	}

	best := selectBestProduct(licenses)

	info := LicenseInfo{
		Description:   cmp.Or(best.Name, best.Description),
		Channel:       best.ProductKeyChannel,
		IsLicensed:    best.LicenseStatus == 1,
		IsEvaluation:  isEvaluationProduct(best),
		RemainingDays: -1,
	}

	switch best.LicenseStatus {
	case 0:
		info.Status = "Unlicensed"
	case 1:
		info.Status = "Licensed"
	case 2:
		info.Status = "OOB Grace"
	case 3:
		info.Status = "OOT Grace"
	case 4:
		info.Status = "Non-Genuine Grace"
	case 5:
		info.Status = "Notification"
	case 6:
		info.Status = "Extended Grace"
	default:
		info.Status = fmt.Sprintf("Unknown (%d)", best.LicenseStatus)
	}

	if best.GracePeriodRemaining > 0 {
		days := int(best.GracePeriodRemaining / (60 * 24))
		info.RemainingDays = days
		if days == 0 {
			hours := best.GracePeriodRemaining / 60
			if hours == 0 {
				info.Remaining = "< 1 hour"
			} else {
				info.Remaining = fmt.Sprintf("%d hours", hours)
			}
		} else {
			info.Remaining = fmt.Sprintf("%d days", days)
		}
		return info
	}

	if info.IsLicensed {
		info.Remaining = "Permanent"
		info.RemainingDays = -1
	} else if info.IsEvaluation {
		info.Remaining = "Expired/Invalid"
		info.RemainingDays = 0
	} else {
		info.Remaining = "Unactivated"
		info.RemainingDays = 0
	}

	return info
}

func formatRemainingTR(remaining string) string {
	switch remaining {
	case "< 1 hour":
		return "1 saatten az"
	case "Permanent":
		return "Kalıcı"
	case "Unactivated":
		return "Aktivasyonsuz"
	case "Expired/Invalid":
		return "Süresi dolmuş"
	}
	s := strings.ReplaceAll(remaining, "days", "gün")
	return strings.ReplaceAll(s, "hours", "saat")
}

type licenseAlarms struct {
	identifier      string
	limit           int
	alertUnlicensed bool
	alarms          alarmSink
	issues          issueSink
}

func (l licenseAlarms) evaluate(info LicenseInfo) {
	// Skip transient WMI/boot errors, unknown statuses and unsupported OSes so open issues do not flap.
	if info.Status == "" || strings.HasPrefix(info.Status, "Unknown") || info.Status == "N/A" {
		return
	}

	isUnactivatedNonEval := !info.IsLicensed && !info.IsEvaluation && info.Remaining == "Unactivated" &&
		(info.Status == "Notification" || info.Status == "Unlicensed")
	if isUnactivatedNonEval && !l.alertUnlicensed {
		l.alarms.Up("license", "Windows License check OK (non-evaluation unactivated, no auto-shutdown risk)")
		l.issues.Up("license", "Windows Lisansı geçerli (Evaluation dışı aktivasyonsuz mod, otomatik kapanma riski yok)")
		return
	}

	limit := l.limit
	if limit <= 0 {
		limit = 30
	}

	if info.RemainingDays != -1 && info.RemainingDays < limit {
		statusTR := info.Status
		switch {
		case statusTR == "Licensed":
			statusTR = "Lisanslı"
		case statusTR == "Unlicensed":
			statusTR = "Lisanssız"
		case strings.Contains(statusTR, "Grace"):
			statusTR = "Deneme Sürümü (Grace)"
		case statusTR == "Notification":
			statusTR = "Bildirim Modu"
		}

		remainingTR := formatRemainingTR(info.Remaining)
		msg := fmt.Sprintf("Windows License expires soon (%s remaining)", info.Remaining)
		issueTitle := fmt.Sprintf("%s Windows Lisansı %d gün içinde bitiyor", l.identifier, info.RemainingDays)
		issueMsg := fmt.Sprintf("Windows Lisans süresi dolmak üzere.\nMinimum Limit: %d gün\nDurum: %s\nKalan Süre: %s",
			limit,
			statusTR,
			remainingTR)

		if info.IsEvaluation && info.RemainingDays == 0 {
			msg = "Windows Evaluation license expired (hourly shutdown risk)"
			issueMsg = fmt.Sprintf("Windows Evaluation lisans süresi doldu.\nMinimum Limit: %d gün\nDurum: %s\nKalan Süre: %s\nNot: Evaluation süresi dolduğu için saatlik otomatik kapanma riski var.",
				limit,
				statusTR,
				remainingTR)
		} else if info.Remaining == "Unactivated" {
			msg = "Windows is unactivated (Notification/Unlicensed)"
			issueMsg = fmt.Sprintf("Windows aktive edilmemiş durumda.\nMinimum Limit: %d gün\nDurum: %s\nKalan Süre: %s",
				limit,
				statusTR,
				remainingTR)
		}

		l.alarms.Down("license", msg, false)
		l.issues.Down("license", issueTitle, issueMsg)
		return
	}

	remainingTR := formatRemainingTR(info.Remaining)
	l.alarms.Up("license", fmt.Sprintf("Windows License is valid (%s remaining)", info.Remaining))
	l.issues.Up("license", fmt.Sprintf("Windows Lisansı geçerli (%s)", remainingTR))
}
