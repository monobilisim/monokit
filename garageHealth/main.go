//go:build linux

package garageHealth

import (
	"fmt"
	"os"

	"github.com/monobilisim/monokit/common"
	"github.com/monobilisim/monokit/common/health"
	"github.com/rs/zerolog/log"
	"github.com/spf13/cobra"
)

func init() {
	common.RegisterComponent(common.Component{
		Name:       "garageHealth",
		EntryPoint: Main,
		Platform:   "linux",
		AutoDetect: DetectGarage,
	})
	health.Register(&GarageHealthProvider{})
}

func DetectGarage() bool {
	if !common.ConfExists("garage") {
		return false
	}
	cfg := loadGarageConfigOrDefault()
	return common.SystemdUnitExists(cfg.Garage.ServiceName)
}

func Main(cmd *cobra.Command, args []string) {
	common.ScriptName = "garageHealth"
	common.TmpDir = common.TmpDir + "garageHealth"
	common.Init()

	common.WrapperGetServiceStatus("garageHealth")

	cfg := loadGarageConfigOrDefault()
	GarageHealthConfig = cfg

	hostname, _ := os.Hostname()
	healthData := CollectGarageHealthData(cfg, hostname)

	if err := common.PostHostHealth("garageHealth", healthData); err != nil {
		log.Error().Err(err).Str("component", "garageHealth").Msg("Failed to POST health data")
	}

	fmt.Println(healthData.RenderAll())
}
