//go:build windows

package shutdownNotifier

import (
	"errors"
	"fmt"
	"os"
	"time"
	"unsafe"

	"github.com/rs/zerolog/log"
	"github.com/spf13/cobra"
	"golang.org/x/sys/windows"
	"golang.org/x/sys/windows/svc"
	"golang.org/x/sys/windows/svc/mgr"
)

// Windows has no counterpart of the Linux systemd unit's ExecStart and
// ExecStop, so a service does both: it sends "server is up" when it starts
// at boot and "shutting down" when Windows sends it the preshutdown
// notification, which comes on shutdown and on restart while the network is
// still up.

const (
	serviceName        = "monokit-shutdown-notifier"
	serviceDisplayName = "Monokit Shutdown Notifier"
	serviceDesc        = "Sends a monokit alarm when this server starts and when it shuts down or restarts."

	// bootWindow: the service starting this soon after boot means the server
	// has just started. Starting it later (install, by hand) sends nothing.
	bootWindow = 10 * time.Minute

	// poweronWindow is how long "server is up" is retried: at boot the service
	// can start before the network and DNS are ready.
	poweronWindow = 15 * time.Minute

	// poweroffWindow caps how long "shutting down" is tried, so an unreachable
	// webhook delays a shutdown by at most that. preshutdownTimeout, how long
	// Windows waits for the service, leaves some slack on top.
	poweroffWindow     = 30 * time.Second
	preshutdownTimeout = 40 * time.Second
)

func isWindowsService() bool {
	ok, err := svc.IsWindowsService()
	return err == nil && ok
}

func runService() {
	if err := svc.Run(serviceName, notifierService{}); err != nil {
		log.Error().Err(err).Str("service", serviceName).Msg("Shutdown notifier service failed")
	}
}

type notifierService struct{}

func (notifierService) Execute(_ []string, r <-chan svc.ChangeRequest, changes chan<- svc.Status) (bool, uint32) {
	changes <- svc.Status{State: svc.StartPending}
	changes <- svc.Status{State: svc.Running, Accepts: svc.AcceptStop | svc.AcceptPreShutdown}

	stop := make(chan struct{})
	defer close(stop)

	if uptime := windows.DurationSinceBoot(); uptime < bootWindow {
		go send("poweron", poweronMessage(), poweronWindow, stop)
	} else {
		log.Info().Dur("uptime", uptime).Msg("Shutdown notifier started long after boot, not sending a server-is-up alarm")
	}

	for c := range r {
		switch c.Cmd {
		case svc.Interrogate:
			changes <- c.CurrentStatus
		case svc.PreShutdown:
			changes <- svc.Status{State: svc.StopPending, WaitHint: uint32(preshutdownTimeout / time.Millisecond)}
			send("poweroff", poweroffMessage(), poweroffWindow, stop)
			return false, 0
		case svc.Stop:
			// Stopped by hand or by monokit: the server is not going down.
			changes <- svc.Status{State: svc.StopPending}
			return false, 0
		}
	}
	return false, 0
}

var InstallCmd = &cobra.Command{
	Use:   "install",
	Short: "Install and start the shutdown notifier Windows service",
	Long: `Installs the ` + serviceName + ` service, which sends an alarm when this
server starts and when it shuts down or restarts. Running it again points the
service at this monokit.exe and refreshes its settings. The service reads
global.yml when it starts: restart it after changing the alarm settings.`,
	Run: func(cmd *cobra.Command, args []string) {
		if err := install(); err != nil {
			fmt.Printf("Failed to install %s: %v\n", serviceName, err)
			os.Exit(1)
		}
		fmt.Printf("Service %s installed and running.\n", serviceName)
	},
}

var RemoveCmd = &cobra.Command{
	Use:   "remove",
	Short: "Stop and remove the shutdown notifier Windows service",
	Run: func(cmd *cobra.Command, args []string) {
		if err := remove(); err != nil {
			fmt.Printf("Failed to remove %s: %v\n", serviceName, err)
			os.Exit(1)
		}
		fmt.Printf("Service %s removed.\n", serviceName)
	},
}

func install() error {
	exePath, err := os.Executable()
	if err != nil {
		return fmt.Errorf("finding monokit.exe: %w", err)
	}

	m, err := mgr.Connect()
	if err != nil {
		return fmt.Errorf("connecting to the service manager: %w", err)
	}
	defer m.Disconnect()

	s, err := m.OpenService(serviceName)
	if err == nil {
		cfg, err := s.Config()
		if err != nil {
			s.Close()
			return fmt.Errorf("reading the service config: %w", err)
		}
		cfg.BinaryPathName = windows.EscapeArg(exePath) + " shutdownNotifier"
		cfg.StartType = mgr.StartAutomatic
		cfg.DisplayName = serviceDisplayName
		cfg.Description = serviceDesc
		if err := s.UpdateConfig(cfg); err != nil {
			s.Close()
			return fmt.Errorf("updating the service config: %w", err)
		}
	} else {
		s, err = m.CreateService(serviceName, exePath, mgr.Config{
			DisplayName: serviceDisplayName,
			Description: serviceDesc,
			StartType:   mgr.StartAutomatic,
		}, "shutdownNotifier")
		if err != nil {
			return fmt.Errorf("creating the service: %w", err)
		}
	}
	defer s.Close()

	info := struct{ timeout uint32 }{uint32(preshutdownTimeout / time.Millisecond)} // SERVICE_PRESHUTDOWN_INFO
	if err := windows.ChangeServiceConfig2(s.Handle, windows.SERVICE_CONFIG_PRESHUTDOWN_INFO, (*byte)(unsafe.Pointer(&info))); err != nil {
		return fmt.Errorf("setting the preshutdown timeout: %w", err)
	}
	// Without the service there is no shutdown notice, so bring it back if it dies.
	if err := s.SetRecoveryActions([]mgr.RecoveryAction{{Type: mgr.ServiceRestart, Delay: time.Minute}}, 24*60*60); err != nil {
		return fmt.Errorf("setting recovery actions: %w", err)
	}

	status, err := s.Query()
	if err != nil {
		return fmt.Errorf("querying the service: %w", err)
	}
	if status.State == svc.Running {
		return nil
	}
	if err := s.Start(); err != nil {
		return fmt.Errorf("starting the service: %w", err)
	}
	return waitFor(s, svc.Running)
}

func remove() error {
	m, err := mgr.Connect()
	if err != nil {
		return fmt.Errorf("connecting to the service manager: %w", err)
	}
	defer m.Disconnect()

	s, err := m.OpenService(serviceName)
	if errors.Is(err, windows.ERROR_SERVICE_DOES_NOT_EXIST) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("opening the service: %w", err)
	}
	defer s.Close()

	if status, err := s.Query(); err == nil && status.State != svc.Stopped {
		if _, err := s.Control(svc.Stop); err != nil {
			return fmt.Errorf("stopping the service: %w", err)
		}
		if err := waitFor(s, svc.Stopped); err != nil {
			return err
		}
	}
	return s.Delete()
}

func waitFor(s *mgr.Service, want svc.State) error {
	for deadline := time.Now().Add(30 * time.Second); time.Now().Before(deadline); time.Sleep(300 * time.Millisecond) {
		status, err := s.Query()
		if err != nil {
			return fmt.Errorf("querying the service: %w", err)
		}
		if status.State == want {
			return nil
		}
	}
	return fmt.Errorf("service did not reach state %d within 30s", want)
}
