package shutdownNotifier

import (
	"fmt"

	"github.com/monobilisim/monokit/common"
	"github.com/spf13/cobra"
)

func Main(cmd *cobra.Command, args []string) {
	common.ScriptName = "shutdownNotifier"
	// The notice is sent once at boot and once at shutdown and never again, so
	// a lockfile left by another monokit run must not stop it.
	common.IgnoreLockfile = true
	common.Init()

	// Windows runs the monokit-shutdown-notifier service as plain
	// "monokit shutdownNotifier"; see InstallCmd.
	if isWindowsService() {
		runService()
		return
	}

	poweron, _ := cmd.Flags().GetBool("poweron")
	poweroff, _ := cmd.Flags().GetBool("poweroff")

	switch {
	case poweron:
		common.Alarm(poweronMessage(), "", "", false)
	case poweroff:
		common.Alarm(poweroffMessage(), "", "", false)
	default:
		fmt.Println("No action specified")
	}
}

func poweronMessage() string {
	return "[ " + common.Config.Identifier + " ] [:info: Info] Server is up..."
}

func poweroffMessage() string {
	return "[ " + common.Config.Identifier + " ] [:warning: Warning] Server is shutting down..."
}
