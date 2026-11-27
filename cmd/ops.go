package cmd

import (
	"bufio"
	"encoding/csv"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/signal"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"github.com/s00500/openscope-cli/internal/device"
	"github.com/s00500/openscope-cli/internal/measure"
	"github.com/s00500/openscope-cli/internal/params"
	"github.com/s00500/openscope-cli/internal/proto"
	"github.com/s00500/openscope-cli/internal/tui"
)

func pressCmd() *cobra.Command {
	var gap time.Duration
	c := &cobra.Command{
		Use:   "press button [count]",
		Short: "Inject button presses (ch1 ch2 move select trigger prm auto save menu up down left right ok)",
		Args:  cobra.RangeArgs(1, 2),
		RunE: func(cmd *cobra.Command, args []string) error {
			id, err := proto.ButtonID(args[0])
			if err != nil {
				return err
			}
			n := 1
			if len(args) == 2 {
				if n, err = strconv.Atoi(args[1]); err != nil || n < 1 || n > 50 {
					return fmt.Errorf("count %q: 1..50", args[1])
				}
			}
			d, err := openDevice()
			if err != nil {
				return err
			}
			defer d.Close()
			for i := 0; i < n; i++ {
				if i > 0 {
					time.Sleep(gap)
				}
				if err := d.Press(id); err != nil {
					return fmt.Errorf("press %d of %d: %w (%d press(es) were queued before it)", i+1, n, err, i)
				}
			}
			fmt.Printf("%s: %d press(es) queued\n", strings.ToUpper(args[0]), n)
			return nil
		},
	}
	c.Flags().DurationVar(&gap, "gap", 150*time.Millisecond, "time between presses")
	return c
}

func actionCmd() *cobra.Command {
	acts := map[string]byte{"meter-reset": proto.ActMeterReset, "save": proto.ActSettingsSave}
	return &cobra.Command{
		Use:   "action meter-reset|save",
		Short: "Run a device action (clear meter min/max/avg, or commit settings to flash now)",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			a, ok := acts[strings.ToLower(args[0])]
			if !ok {
				return fmt.Errorf("unknown action %q: meter-reset or save", args[0])
			}
			d, err := openDevice()
			if err != nil {
				return err
			}
			defer d.Close()
			if err := d.Action(a, 0); err != nil {
				return err
			}
			fmt.Println(args[0] + ": done")
			return nil
		},
	}
}

func meterCmd() *cobra.Command {
	var watch bool
	var interval time.Duration
	var logPath string
	var count int
	c := &cobra.Command{
		Use:   "meter",
		Short: "Read the multimeter (one reading, or --watch / --log for a stream)",
		Example: `  openscope meter
  openscope meter --watch
  openscope meter --log dmm.csv --count 1000`,
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			d, err := openDevice()
			if err != nil {
				return err
			}
			defer d.Close()
			if !watch && logPath == "" && count == 0 {
				r, err := d.Meter()
				if err != nil {
					return err
				}
				if flagJSON {
					return printJSON(r)
				}
				printMeter(r)
				return nil
			}

			var w *csv.Writer
			if logPath != "" {
				f, err := os.OpenFile(logPath, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o644)
				if err != nil {
					return err
				}
				defer f.Close()
				info, _ := f.Stat()
				w = csv.NewWriter(f)
				defer w.Flush()
				if info.Size() == 0 {
					_ = w.Write([]string{"time", "update_count", "value", "unit", "display", "raw_bcd", "decimal_pos", "result", "ac", "autorange", "hold", "submode"})
				}
			}
			stop := make(chan os.Signal, 1)
			signal.Notify(stop, os.Interrupt)
			var last uint32
			got := 0
			for count == 0 || got < count {
				select {
				case <-stop:
					return nil
				default:
				}
				r, err := d.Meter()
				var nak *proto.NakError
				if errors.As(err, &nak) && nak.Code == proto.ErrNotReady {
					time.Sleep(interval)
					continue
				}
				if err != nil {
					return err
				}
				if r.UpdateCount != last {
					last = r.UpdateCount
					got++
					now := time.Now()
					if w != nil {
						_ = w.Write([]string{now.Format(time.RFC3339Nano), fmt.Sprint(r.UpdateCount),
							strconv.FormatFloat(float64(r.Value), 'g', 7, 32), r.Unit, r.Display,
							fmt.Sprint(r.RawBCD), fmt.Sprint(r.DecimalPos), r.Result(),
							fmt.Sprint(r.AC()), fmt.Sprint(r.Autorange()), fmt.Sprint(r.Hold()), fmt.Sprint(r.Submode)})
						w.Flush()
					}
					switch {
					case flagJSON:
						b, _ := json.Marshal(r)
						fmt.Println(string(b))
					case watch || w == nil:
						fmt.Printf("%s  ", now.Format("15:04:05.000"))
						printMeter(r)
					default:
						fmt.Printf("\r%d readings logged, last %s %s   ", got, r.Display, r.Unit)
					}
				}
				time.Sleep(interval)
			}
			if w != nil && !watch {
				fmt.Println()
			}
			return nil
		},
	}
	c.Flags().BoolVarP(&watch, "watch", "w", false, "print every new reading until Ctrl-C")
	c.Flags().DurationVar(&interval, "interval", 200*time.Millisecond, "poll period (the meter updates at ~4 Hz)")
	c.Flags().StringVar(&logPath, "log", "", "append readings to a CSV file (raw BCD kept next to the value)")
	c.Flags().IntVarP(&count, "count", "n", 0, "stop after N new readings")
	return c
}

func printMeter(r proto.MeterReading) {
	flags := []string{}
	if r.AC() {
		flags = append(flags, "AC")
	}
	if r.Autorange() {
		flags = append(flags, "auto")
	}
	if r.Hold() {
		flags = append(flags, "HOLD")
	}
	if r.Result() != "normal" {
		flags = append(flags, r.Result())
	}
	fmt.Printf("%s %s  [%s]  raw %d dp %d  #%d\n", r.Display, r.Unit, strings.Join(flags, " "), r.RawBCD, r.DecimalPos, r.UpdateCount)
}

func captureCmd() *cobra.Command {
	var frames int
	var chans string
	var out string
	var wait time.Duration
	c := &cobra.Command{
		Use:   "capture",
		Short: "Grab scope captures (summaries, or samples to --out file.csv / file.json)",
		Example: `  openscope capture
  openscope capture --frames 20 --channels 1,2 --out run.csv`,
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			mask := byte(0)
			for _, c := range strings.Split(chans, ",") {
				switch strings.TrimSpace(strings.ToLower(strings.TrimPrefix(strings.ToLower(c), "ch"))) {
				case "1":
					mask |= proto.WaveMaskCH1
				case "2":
					mask |= proto.WaveMaskCH2
				default:
					return fmt.Errorf("channel %q: 1 or 2", c)
				}
			}
			d, err := openDevice()
			if err != nil {
				return err
			}
			defer d.Close()
			var all [][]proto.Waveform
			var last uint32
			deadline := time.Now().Add(wait)
			for len(all) < frames {
				if time.Now().After(deadline) {
					return fmt.Errorf("only %d of %d distinct captures within %s (is the scope stopped, or NORMAL/SINGLE without a trigger?)", len(all), frames, wait)
				}
				ws, err := d.Waveform(mask)
				if err != nil {
					return err
				}
				if ws[0].FrameID == last {
					time.Sleep(40 * time.Millisecond)
					continue
				}
				last = ws[0].FrameID
				all = append(all, ws)
			}
			if out == "" {
				for _, ws := range all {
					for _, w := range ws {
						s := measure.Summarize(w)
						if flagJSON {
							b, _ := json.Marshal(s)
							fmt.Println(string(b))
							continue
						}
						printSummary(w, s)
					}
				}
				return nil
			}
			return writeCapture(out, all)
		},
	}
	c.Flags().IntVarP(&frames, "frames", "n", 1, "distinct captures to collect")
	c.Flags().StringVarP(&chans, "channels", "c", "1,2", "channels: 1, 2 or 1,2")
	c.Flags().StringVarP(&out, "out", "o", "", "write samples to .csv (long format) or .json")
	c.Flags().DurationVar(&wait, "wait", 15*time.Second, "give up after this long")
	return c
}

func printSummary(w proto.Waveform, s measure.Summary) {
	vpp := "Vpp --"
	if s.VppVolts != nil {
		vpp = "Vpp " + params.FormatVolts(*s.VppVolts)
	}
	f := "f --"
	if s.FrequencyHz != nil {
		f = "f " + params.FormatHz(*s.FrequencyHz)
	}
	fmt.Printf("#%d %s  range %d  %s  %s  mean %.1f  min %d  max %d  (%s; %s)\n",
		w.FrameID, w.ChannelName(), w.VdivIdx, vpp, f, s.Mean, s.Min, s.Max, s.VppNote, s.FreqNote)
}

func writeCapture(path string, all [][]proto.Waveform) error {
	f, err := os.Create(path)
	if err != nil {
		return err
	}
	defer f.Close()
	switch strings.ToLower(filepath.Ext(path)) {
	case ".json":
		type rec struct {
			proto.Waveform
			Samples []int           `json:"samples"`
			Summary measure.Summary `json:"summary"`
		}
		var recs []rec
		for _, ws := range all {
			for _, w := range ws {
				s := make([]int, len(w.Samples))
				for i, b := range w.Samples {
					s[i] = int(b)
				}
				recs = append(recs, rec{w, s, measure.Summarize(w)})
			}
		}
		enc := json.NewEncoder(f)
		enc.SetIndent("", " ")
		if err := enc.Encode(recs); err != nil {
			return err
		}
	default:
		bw := bufio.NewWriter(f)
		cw := csv.NewWriter(bw)
		_ = cw.Write([]string{"frame_id", "channel", "index", "count", "sample_rate_hz", "uv_per_div", "counts_per_div", "head_skip", "time_ordered"})
		for _, ws := range all {
			for _, w := range ws {
				for i, b := range w.Samples {
					_ = cw.Write([]string{fmt.Sprint(w.FrameID), w.ChannelName(), fmt.Sprint(i), fmt.Sprint(b),
						fmt.Sprint(w.SampleRateHz), fmt.Sprint(w.UVPerDiv), fmt.Sprint(w.CountsPerDiv),
						fmt.Sprint(w.HeadSkip), fmt.Sprint(w.TimeOrdered())})
				}
			}
		}
		cw.Flush()
		if err := bw.Flush(); err != nil {
			return err
		}
	}
	n := 0
	for _, ws := range all {
		n += len(ws)
	}
	fmt.Printf("wrote %d capture(s), %d channel record(s) to %s\n", len(all), n, path)
	return nil
}

func liveCmd() *cobra.Command {
	var poll time.Duration
	var toScope bool
	var shots string
	c := &cobra.Command{
		Use:   "live",
		Short: "Full-screen live scope view with keyboard control",
		Long: `A live view of both channels, drawn from the device's own committed captures
(never the demo trace). Keys change settings on the device; press ? for help.

The view holds the serial port. Other openscope commands run meanwhile go
through it, and the status line shows each write they make.`,
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			ln, err := ownerListen()
			if err != nil {
				return err
			}
			if ln != nil {
				defer ln.Close()
			}
			d, err := device.Open(flagPort)
			if err != nil {
				return err
			}
			defer d.Close()
			if toScope {
				if _, err := d.SetMode(0); err != nil {
					return fmt.Errorf("switching to scope mode: %w", err)
				}
			}
			return tui.Run(d, tui.Options{PollInterval: poll, ShotDir: shots, Broker: ln})
		},
	}
	c.Flags().DurationVar(&poll, "poll", 60*time.Millisecond, "state poll period")
	c.Flags().BoolVar(&toScope, "scope", false, "switch the device to scope mode first")
	c.Flags().StringVar(&shots, "shots", "", "directory for screenshots taken with S (default: current directory)")
	return c
}

func shellCmd() *cobra.Command {
	var timeout time.Duration
	c := &cobra.Command{
		Use:   "shell [command ...]",
		Short: "Run debug-shell commands on the same port (interactive without arguments)",
		Example: `  openscope shell version
  openscope shell "fpga scope cal"
  openscope shell`,
		RunE: func(cmd *cobra.Command, args []string) error {
			d, err := openShell()
			if err != nil {
				return err
			}
			defer d.Close()
			if len(args) > 0 {
				out, err := d.Shell(strings.Join(args, " "), timeout)
				if err != nil {
					return err
				}
				fmt.Println(out)
				return nil
			}
			on := d.Port()
			if v := via(d); v != "" {
				on += " via " + v
			}
			fmt.Fprintf(os.Stderr, "OpenScope shell on %s (Ctrl-D to quit)\n", on)
			sc := bufio.NewScanner(os.Stdin)
			for {
				fmt.Fprint(os.Stderr, "openscope> ")
				if !sc.Scan() {
					fmt.Fprintln(os.Stderr)
					return sc.Err()
				}
				line := strings.TrimSpace(sc.Text())
				if line == "" {
					continue
				}
				if line == "exit" || line == "quit" {
					return nil
				}
				out, err := d.Shell(line, timeout)
				if err != nil {
					fmt.Fprintln(os.Stderr, "error:", err)
					continue
				}
				fmt.Println(out)
			}
		},
	}
	c.Flags().DurationVar(&timeout, "timeout", 5*time.Second, "time to wait for the prompt")
	return c
}
