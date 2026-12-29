//go:build !windows

package shutdownNotifier

import (
	"fmt"

	"github.com/spf13/cobra"
)

func isWindowsService() bool { return false }

func runService() {}

var InstallCmd = &cobra.Command{
	Use:   "install",
	Short: "Install the shutdown notifier as a Windows service",
	Run: func(cmd *cobra.Command, args []string) {
		fmt.Println("The shutdown notifier service is only for Windows; on Linux a systemd unit runs --poweron and --poweroff.")
	},
}

var RemoveCmd = &cobra.Command{
	Use:   "remove",
	Short: "Remove the shutdown notifier Windows service",
	Run: func(cmd *cobra.Command, args []string) {
		fmt.Println("The shutdown notifier service is only for Windows.")
	},
}
