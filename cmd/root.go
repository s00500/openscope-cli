// Package cmd holds the openscope CLI commands.
package cmd

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"

	"github.com/spf13/cobra"

	"github.com/s00500/openscope-cli/internal/broker"
	"github.com/s00500/openscope-cli/internal/device"
	"github.com/s00500/openscope-cli/internal/link"
	"github.com/s00500/openscope-cli/internal/proto"
)

var (
	flagPort   string
	flagJSON   bool
	flagDirect bool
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
what the instrument did.

While ` + "`openscope web`" + ` or ` + "`openscope live`" + ` runs, it holds the port, and every other
command sends its requests through it instead: the page or the live view
keeps running and shows each write. --direct opens the port instead.`,
		SilenceUsage:  true,
		SilenceErrors: true,
	}
	root.PersistentFlags().StringVarP(&flagPort, "port", "p", "", "serial port (default: first OpenScope found by USB id)")
	root.PersistentFlags().BoolVar(&flagJSON, "json", false, "machine-readable output")
	root.PersistentFlags().BoolVar(&flagDirect, "direct", false, "open the serial port even when openscope web or live is running")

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
	case errors.Is(err, link.ErrBusy):
		if c, derr := broker.Dial(); derr == nil {
			c.Close()
			return err.Error() + ": " + c.Hello().String() + " holds it; without --direct, commands go through it"
		}
		return err.Error() + " (a program that does not share it: a serial terminal, or an openscope build from before sharing)"
	}
	return err.Error()
}

// openDevice reaches the scope through the openscope web or live that holds
// it, else opens the port.
func openDevice() (device.Scope, error) {
	if c := dialOwner(); c != nil {
		return c, nil
	}
	return device.Open(flagPort)
}

// openShell is openDevice for the debug shell: without a running owner it
// opens the port without the binary protocol check, so it works on firmware
// that predates the remote protocol.
func openShell() (device.Scope, error) {
	if c := dialOwner(); c != nil {
		return c, nil
	}
	return device.OpenShell(flagPort)
}

// dialOwner connects to a running openscope web or live, unless --direct is
// given or --port names another device than the one it holds.
func dialOwner() *broker.Client {
	if flagDirect {
		return nil
	}
	c, err := broker.Dial()
	if err != nil {
		return nil
	}
	if flagPort != "" && filepath.Clean(flagPort) != filepath.Clean(c.Port()) {
		c.Close()
		return nil
	}
	return c
}

// via names the owner a command went through, "" for the port itself.
func via(d device.Scope) string {
	if c, ok := d.(*broker.Client); ok {
		return c.Hello().String()
	}
	return ""
}

func printJSON(v any) error {
	enc := json.NewEncoder(os.Stdout)
	enc.SetIndent("", "  ")
	return enc.Encode(v)
}
