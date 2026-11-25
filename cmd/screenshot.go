package cmd

import (
	"fmt"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"github.com/s00500/openscope-cli/internal/device"
	"github.com/s00500/openscope-cli/internal/screenshot"
)

func screenshotCmd() *cobra.Command {
	var scale int
	var region string
	var noHold, torn bool
	var timeout time.Duration
	c := &cobra.Command{
		Use:     "screenshot [file.png | dir]",
		Aliases: []string{"shot"},
		Short:   "Save the device's LCD as a PNG",
		Long: `Save what the device's screen shows as a PNG (default
openscope-YYYYMMDD-HHMMSS.png in the current directory).

The image comes from the firmware's LCD shadow, so colours are rounded to its
16-colour palette: close to the panel, not pixel-exact. It is checked by CRC
and never saved from a corrupt transfer.

A screen that redraws during the transfer arrives torn. On a running scope the
command then pauses RUN for the capture and restarts it (--no-hold to never
touch the device state). Works on any OpenScope build with the debug shell;
pausing RUN needs the remote-control firmware.`,
		Example: `  openscope screenshot
  openscope screenshot shots/
  openscope screenshot trace.png --scale 1
  openscope screenshot --region 0,0,320,20 header.png`,
		Args: cobra.MaximumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			var reg []int
			if region != "" {
				parts := strings.Split(region, ",")
				if len(parts) != 4 {
					return fmt.Errorf("--region %q: want x,y,w,h", region)
				}
				for _, p := range parts {
					v, err := strconv.Atoi(strings.TrimSpace(p))
					if err != nil || v < 0 {
						return fmt.Errorf("--region %q: want x,y,w,h", region)
					}
					reg = append(reg, v)
				}
			}
			d, err := device.OpenShell(flagPort)
			if err != nil {
				return err
			}
			defer d.Close()
			res, err := screenshot.Capture(d, screenshot.Options{
				Region: reg, Hold: !noHold, AllowTorn: torn, Timeout: timeout,
			})
			if res.ResumeErr != nil {
				fmt.Fprintf(os.Stderr, "warning: RUN was paused for the capture and could not be restarted: %v\n", res.ResumeErr)
			}
			if err != nil {
				return err
			}
			path := ""
			if len(args) == 1 {
				path = args[0]
			}
			path, err = screenshot.Save(path, res.Screen, scale)
			if err != nil {
				return err
			}
			if flagJSON {
				return printJSON(map[string]any{
					"path": path, "width": res.Screen.W, "height": res.Screen.H, "scale": scale,
					"torn": res.Screen.Torn, "held": res.Held, "attempts": res.Attempts,
				})
			}
			var notes []string
			if res.Held {
				notes = append(notes, "RUN paused for the capture")
			}
			if res.Screen.Torn {
				notes = append(notes, "TORN: rows may come from different frames")
			}
			note := ""
			if len(notes) > 0 {
				note = "; " + strings.Join(notes, "; ")
			}
			fmt.Printf("saved %s (%dx%d at x%d, CRC checked%s)\n", path, res.Screen.W, res.Screen.H, scale, note)
			return nil
		},
	}
	c.Flags().IntVar(&scale, "scale", 2, "pixel scale (1 = the panel's 320x240)")
	c.Flags().StringVar(&region, "region", "", "capture only x,y,w,h (a static region passes even while the trace moves)")
	c.Flags().BoolVar(&noHold, "no-hold", false, "never pause RUN, even if the screen keeps changing")
	c.Flags().BoolVar(&torn, "torn", false, "save a torn capture rather than fail")
	c.Flags().DurationVar(&timeout, "timeout", 10*time.Second, "time allowed per transfer")
	return c
}
