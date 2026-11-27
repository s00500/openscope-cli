package cmd

import (
	"context"
	"errors"
	"fmt"
	"net"
	"os"
	"os/exec"
	"os/signal"
	"runtime"
	"syscall"
	"time"

	"github.com/spf13/cobra"

	"github.com/s00500/openscope-cli/internal/broker"
	"github.com/s00500/openscope-cli/internal/device"
	"github.com/s00500/openscope-cli/internal/web"
)

func webCmd() *cobra.Command {
	var addr string
	var poll time.Duration
	var openPage bool
	c := &cobra.Command{
		Use:   "web",
		Short: "Serve a browser UI: live scope, meter, generator, every setting",
		Long: `Serve the instrument in a browser: the live scope view with its controls, the
multimeter with a reading log, the signal generator, every setting, the
device's screen and its keys.

The server holds the serial port, like ` + "`openscope live`" + `, and any number of browser
tabs can watch it. It waits for the scope if none is plugged in yet, and
follows it through a replug. Other openscope commands run meanwhile (by you
or an agent) go through it, and the page shows each write they make.

It listens on localhost only. --addr 0.0.0.0:8053 makes it reachable from
the network, for example from a tablet next to the bench; there is no login,
so anyone who can reach that address can change the scope's settings.`,
		Example: `  openscope web
  openscope web --open
  openscope web --addr 0.0.0.0:8053`,
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			host, port, err := net.SplitHostPort(addr)
			if err != nil {
				return fmt.Errorf("--addr %q: want host:port, such as localhost:8053", addr)
			}
			local := isLoopback(host)
			bl, err := ownerListen()
			if err != nil {
				return err
			}
			if bl != nil {
				defer bl.Close()
			}
			ln, err := net.Listen("tcp", addr)
			if err != nil {
				return err
			}

			show := host
			if !local {
				show = "<this machine's address>"
			}
			if show == "" || show == "127.0.0.1" || show == "::1" {
				show = "localhost"
			}
			url := "http://" + net.JoinHostPort(show, port) + "/"
			// Commands sharing the scope run on this machine: tell them a
			// local address even when the page is served to the network.
			localURL := url
			if ip := net.ParseIP(host); host == "" || (ip != nil && ip.IsUnspecified()) {
				localURL = "http://" + net.JoinHostPort("localhost", port) + "/"
			}
			srv := web.New(web.Options{
				Open: func() (web.Instrument, error) {
					d, err := device.Open(flagPort)
					if err != nil {
						return nil, err
					}
					return web.Device{Device: d}, nil
				},
				PollInterval: poll,
				AnyHost:      !local,
				Logf: func(format string, a ...any) {
					fmt.Fprintf(os.Stderr, "%s  %s\n", time.Now().Format("15:04:05"), fmt.Sprintf(format, a...))
				},
				Broker: bl,
				URL:    localURL,
			})
			fmt.Fprintf(os.Stderr, "OpenScope web UI on %s (Ctrl-C to stop)\n", url)
			if !local {
				fmt.Fprintln(os.Stderr, "warning: listening beyond localhost without a login: anyone who can reach this port can change the scope's settings")
			}
			if openPage && local {
				openBrowser(url)
			}

			ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
			defer stop()
			return srv.Serve(ctx, ln)
		},
	}
	c.Flags().StringVar(&addr, "addr", "localhost:8053", "listen address (host:port)")
	c.Flags().DurationVar(&poll, "poll", 60*time.Millisecond, "state poll period")
	c.Flags().BoolVar(&openPage, "open", false, "open the page in the default browser")
	return c
}

// ownerListen opens the socket other openscope commands reach the device
// through while this one holds it. Another web or live already holding the
// scope is an error. Any other failure only costs the sharing: a warning,
// and a nil listener.
func ownerListen() (net.Listener, error) {
	ln, err := broker.Listen()
	var running *broker.RunningError
	switch {
	case errors.As(err, &running):
		return nil, err
	case err != nil:
		fmt.Fprintf(os.Stderr, "warning: other openscope commands cannot share the scope while this runs: %v\n", err)
		return nil, nil
	}
	return ln, nil
}

func isLoopback(host string) bool {
	if host == "localhost" {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}

func openBrowser(url string) {
	var c *exec.Cmd
	switch runtime.GOOS {
	case "darwin":
		c = exec.Command("open", url)
	case "windows":
		c = exec.Command("rundll32", "url.dll,FileProtocolHandler", url)
	default:
		c = exec.Command("xdg-open", url)
	}
	if err := c.Start(); err != nil {
		fmt.Fprintln(os.Stderr, "could not open a browser:", err)
		return
	}
	go c.Wait()
}
