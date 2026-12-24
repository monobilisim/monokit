package iisHealth

import (
	"fmt"
	"strings"

	"github.com/monobilisim/monokit/common"
)

// Render draws the run's results for the terminal.
func (h *HealthData) Render() string {
	var sb strings.Builder

	if h.ConfigError != "" {
		sb.WriteString(common.SectionTitle("Configuration Error"))
		sb.WriteString("\n  " + h.ConfigError + " (using defaults)\n\n")
	}

	if len(h.Services) > 0 {
		sb.WriteString(common.SectionTitle("Services"))
		sb.WriteString("\n")
		for _, s := range h.Services {
			label := s.Name + " (" + s.DisplayName + ")"
			if !s.Installed {
				sb.WriteString(common.SimpleStatusListItem(label, "not installed", false) + "\n")
				continue
			}
			state := s.State
			if s.StartType != "" {
				state += ", " + strings.ToLower(s.StartType) + " start"
			}
			sb.WriteString(common.SimpleStatusListItem(label, state, s.running()) + "\n")
		}
		sb.WriteString("\n")
	}

	if h.Error != "" {
		sb.WriteString(common.SectionTitle("Error"))
		sb.WriteString("\n  " + h.Error + "\n")
		sb.WriteString("\n  Last checked: " + h.LastChecked + "\n")
		return sb.String()
	}

	sb.WriteString(common.SectionTitle("Application Pools"))
	sb.WriteString("\n")
	if len(h.AppPools) == 0 {
		sb.WriteString("  No application pools\n")
	}
	for _, p := range h.AppPools {
		ok := running(p.State) || !p.Alarm
		sb.WriteString(common.SimpleStatusListItem(p.Name, p.State+poolNote(p), ok) + "\n")
		if p.Alarm && len(p.Apps) > 0 {
			sb.WriteString("          └─ serves " + listShort(p.Apps, 5) + "\n")
		}
		if p.LastEvent != nil {
			sb.WriteString("          └─ WAS: " + shorten(p.LastEvent.Message, 96) + "\n")
		}
	}
	sb.WriteString("\n")

	sb.WriteString(common.SectionTitle("Sites"))
	sb.WriteString("\n")
	if len(h.Sites) == 0 {
		sb.WriteString("  No sites\n")
	}
	for _, s := range h.Sites {
		ok := running(s.State) || !s.Alarm
		sb.WriteString(common.SimpleStatusListItem(s.Name, s.State+siteNote(s), ok) + "\n")
	}
	sb.WriteString("\n")

	if h.Certificates != nil {
		sb.WriteString(common.SectionTitle(fmt.Sprintf("Certificates (alarm at %d days left)", h.CertExpiryDays)))
		sb.WriteString("\n")
		if len(h.Certificates) == 0 {
			sb.WriteString("  No HTTPS bindings on running sites\n")
		}
		for _, c := range h.Certificates {
			sb.WriteString(common.SimpleStatusListItem(c.Endpoint, certLine(c), c.Status == CertValid) + "\n")
			if c.Problem != "" {
				sb.WriteString("          └─ " + c.Problem + "\n")
			}
		}
		sb.WriteString("\n")
	}

	sb.WriteString("  Last checked: " + h.LastChecked + "\n")
	return sb.String()
}

func poolNote(p AppPool) string {
	if running(p.State) {
		return ""
	}
	switch {
	case p.Excluded:
		return " (excluded)"
	case !p.AutoStart:
		return " (autoStart off)"
	case len(p.Apps) == 0:
		return " (no applications)"
	}
	return ""
}

func siteNote(s Site) string {
	if running(s.State) {
		return ""
	}
	switch {
	case s.Excluded:
		return " (excluded)"
	case !s.ServerAutoStart:
		return " (serverAutoStart off)"
	}
	return ""
}

func certLine(c CertInfo) string {
	if c.Status == CertError || c.NotAfter == nil || c.DaysLeft == nil {
		return c.Status
	}
	date := c.NotAfter.Local().Format("2006-01-02")
	if c.Status == CertExpired {
		return fmt.Sprintf("%s (on %s)", c.Status, date)
	}
	return fmt.Sprintf("%s (%s left, %s)", c.Status, formatDays(*c.DaysLeft), date)
}
