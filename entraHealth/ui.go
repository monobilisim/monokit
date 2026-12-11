package entraHealth

import (
	"fmt"
	"strconv"
	"strings"

	"github.com/monobilisim/monokit/common"
)

// Render draws the run's results for the terminal.
func (h *HealthData) Render() string {
	var sb strings.Builder

	if h.Error != "" {
		sb.WriteString(common.SectionTitle("Configuration Error"))
		sb.WriteString("\n")
		sb.WriteString("  " + h.Error + "\n")
		return sb.String()
	}

	title := "Microsoft App Secrets"
	if len(h.NotifyDays) > 0 {
		days := make([]string, len(h.NotifyDays))
		for i, d := range h.NotifyDays {
			days[i] = strconv.Itoa(d)
		}
		title += " (alarms at " + strings.Join(days, ", ") + " days left)"
	}
	sb.WriteString(common.SectionTitle(title))
	sb.WriteString("\n")

	if len(h.Apps) == 0 {
		sb.WriteString("  No apps configured in entra.yml\n")
		return sb.String()
	}

	for _, r := range h.Apps {
		ok := r.Status == StatusValid
		sb.WriteString(common.SimpleStatusListItem(r.Name, statusLine(r), ok))
		sb.WriteString("\n")
		if r.Problem != "" {
			sb.WriteString("          └─ " + r.Problem + "\n")
		}
		if r.Note != "" {
			sb.WriteString("          └─ Note: " + r.Note + "\n")
		}
	}

	sb.WriteString("\n  Last checked: " + h.LastChecked + "\n")
	return sb.String()
}

func statusLine(r AppResult) string {
	var details []string
	switch {
	case r.NeverExpires:
		details = append(details, "never expires")
	case r.ExpiresAt != nil && r.DaysLeft != nil && *r.DaysLeft >= 0 && r.Status != StatusExpired:
		details = append(details, fmt.Sprintf("%s left, %s", formatDays(*r.DaysLeft), r.ExpiresAt.Local().Format("2006-01-02")))
	case r.ExpiresAt != nil:
		details = append(details, "on "+r.ExpiresAt.Local().Format("2006-01-02"))
	case r.Problem == "" && !r.Expired:
		details = append(details, "expiry not tracked")
	}
	switch r.ExpirySource {
	case SourceGraph:
		details = append(details, "from Graph")
	case SourceConfig:
		details = append(details, "from entra.yml")
	}
	if len(details) == 0 {
		return r.Status
	}
	return r.Status + " (" + strings.Join(details, ", ") + ")"
}
