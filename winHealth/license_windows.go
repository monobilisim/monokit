//go:build windows

package winHealth

import (
	"github.com/rs/zerolog/log"
	"github.com/yusufpapurcu/wmi"
)

func GetWindowsLicenseStatus() LicenseInfo {
	var licenses []SoftwareLicensingProduct

	query := "SELECT Name, Description, LicenseStatus, LicenseStatusReason, ApplicationID, ProductKeyChannel, PartialProductKey, GracePeriodRemaining, EvaluationEndDate FROM SoftwareLicensingProduct WHERE ApplicationID = '" + windowsAppID + "' AND PartialProductKey IS NOT NULL"

	err := wmi.Query(query, &licenses)
	if err != nil {
		log.Error().Err(err).Msg("Failed to query Windows License info via WMI")
		return LicenseInfo{
			Status:        "Unknown",
			Description:   "Error querying WMI",
			IsLicensed:    false,
			RemainingDays: -1,
		}
	}

	return licenseFromProducts(licenses)
}
