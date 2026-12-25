package winHealth

import (
	"fmt"
	"strings"

	"github.com/monobilisim/monokit/common"
)

// render draws the RDS licensing section of the winHealth box.
func (r *RDSInfo) render() string {
	var sb strings.Builder
	item := func(label, state string, ok bool) {
		sb.WriteString(common.SimpleStatusListItem(label, state, ok) + "\n")
	}
	note := func(text string) { sb.WriteString("          └─ " + text + "\n") }

	if sh := r.SessionHost; sh != nil {
		sb.WriteString(common.SectionTitle("RDS Licensing (Session Host)") + "\n")
		item("Licensing mode", sh.LicensingMode, sessionLicensing(sh.LicensingType))
		if sh.Error != "" {
			item("License servers", "unknown", false)
			note(sh.Error)
		} else if len(sh.LicenseServers) == 0 {
			item("License servers", "none set", false)
		}
		for _, s := range sh.LicenseServers {
			state := "usable"
			if !s.Valid {
				en, _ := lsConnectivityProblem(s.Status)
				state = en
			}
			item("License server "+s.Name, state, s.Valid)
		}

		healthy := len(sh.Problems) == 0 && sh.Error == ""
		switch {
		case sh.GraceDaysLeft < 0:
			item("Grace period", "unknown", healthy)
		case sh.GraceDaysLeft == 0:
			item("Grace period", "ended", healthy)
		default:
			item("Grace period", formatDays(sh.GraceDaysLeft)+" left", healthy || !sh.Alarm)
		}
		if len(sh.Problems) > 0 && !sh.Alarm {
			note(fmt.Sprintf("alarmed when fewer than %d days of grace are left", licenseLimit()))
		}
	}

	if ls := r.LicenseServer; ls != nil {
		if r.SessionHost != nil {
			sb.WriteString("\n")
		}
		sb.WriteString(common.SectionTitle("RDS Licensing (License Server)") + "\n")
		running := strings.EqualFold(ls.ServiceState, "Running")
		item("TermServLicensing", ls.ServiceState, running)
		if running {
			switch {
			case ls.Activated == nil:
				item("Activation", "unknown", true)
			case *ls.Activated:
				item("Activation", "activated", true)
			default:
				item("Activation", "not activated", false)
			}
			if ls.Error != "" {
				item("CALs", "unknown", false)
				note(ls.Error)
			} else {
				groups := calGroups(ls.KeyPacks)
				if len(groups) == 0 {
					item("CALs", "none installed", false)
				}
				for _, g := range groups {
					item(g.Kind, fmt.Sprintf("%d of %d free", g.Available, g.Total), g.Available > 0)
				}
				if ls.TemporaryLicenses > 0 {
					item("Temporary licenses", fmt.Sprintf("%d issued", ls.TemporaryLicenses), false)
				}
				for _, p := range ls.CALProblems {
					if strings.HasPrefix(p, "CAL pack") {
						note(p)
					}
				}
			}
		}
	}
	return sb.String()
}
