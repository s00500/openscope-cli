// Package cmd holds the openscope CLI commands.
package cmd

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"

	"github.com/spf13/cobra"

	"github.com/s00500/openscope-cli/internal/device"
	"github.com/s00500/openscope-cli/internal/link"
	"github.com/s00500/openscope-cli/internal/proto"
)

var (
	flagPort string
	flagJSON bool
)

// Root builds the command tree.
func Root() *cobra.Command {
	root := &cobra.Command{
		Use:   "openscope",
		Short: "Control an FNIRSI 2C53T running OpenScope firmware over USB",
		Long: `openscope talks to an FNIRSI 2C53T running OpenScope firmware over its USB
serial port (the remote protocol from issue #10: binary frames next to the
ASCII debug shell). It switches modes, reads and writes every setting, logs the
multimeter and shows a live scope view.

Every write goes through the device's input task, exactly like a button press,
and the device answers with its state read back afterwards, so what you see is
what the instrument did.`,
		SilenceUsage:  true,
		SilenceErrors: true,
	}
	root.PersistentFlags().StringVarP(&flagPort, "port", "p", "", "serial port (default: first OpenScope found by USB id)")
	root.PersistentFlags().BoolVar(&flagJSON, "json", false, "machine-readable output")

	root.AddCommand(portsCmd(), infoCmd(), modeCmd(), getCmd(), setCmd(), paramsCmd(),
		pressCmd(), actionCmd(), meterCmd(), captureCmd(), screenshotCmd(), liveCmd(), webCmd(), shellCmd())
	return root
}

// Execute runs the CLI and returns the process exit code.
func Execute() int {
	if err := Root().Execute(); err != nil {
		fmt.Fprintln(os.Stderr, "openscope: "+explain(err))
		return 1
	}
	return 0
}

// explain turns an error into one readable line.
func explain(err error) string {
	var nak *proto.NakError
	switch {
	case errors.Is(err, link.ErrNoDevice):
		return err.Error() + " (is the scope on, running OpenScope, and plugged in? `openscope ports` lists candidates)"
	case errors.As(err, &nak) && nak.Code == proto.ErrUnknownCmd:
		return err.Error() + "; flash a firmware with the remote-control surface (feat/remote-control)"
	}
	return err.Error()
}

func openDevice() (*device.Device, error) {
	return device.Open(flagPort)
}

func printJSON(v any) error {
	enc := json.NewEncoder(os.Stdout)
	enc.SetIndent("", "  ")
	return enc.Encode(v)
}
