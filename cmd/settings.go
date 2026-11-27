package cmd

import (
	"errors"
	"fmt"
	"sort"
	"strings"

	"github.com/spf13/cobra"

	"github.com/s00500/openscope-cli/internal/device"
	"github.com/s00500/openscope-cli/internal/params"
	"github.com/s00500/openscope-cli/internal/proto"
)

func modeCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "mode [scope|meter|siggen|settings]",
		Short: "Show or switch the device mode",
		Long: `Without an argument, print the current mode. With one, switch to it the way
MENU does (same FPGA entry and settings flush), but directly.`,
		Args:      cobra.MaximumNArgs(1),
		ValidArgs: proto.ModeNames,
		RunE: func(cmd *cobra.Command, args []string) error {
			d, err := openDevice()
			if err != nil {
				return err
			}
			defer d.Close()
			var st proto.State
			if len(args) == 0 {
				st, err = d.State()
			} else {
				var m byte
				if m, err = proto.ModeByName(args[0]); err != nil {
					return err
				}
				st, err = d.SetMode(m)
			}
			if err != nil {
				return err
			}
			mode := proto.ModeName(st.Int(proto.KeyMode, -1))
			if flagJSON {
				return printJSON(map[string]string{"mode": mode})
			}
			fmt.Println(mode)
			return nil
		},
	}
}

func getCmd() *cobra.Command {
	var all bool
	c := &cobra.Command{
		Use:   "get [name|prefix ...]",
		Short: "Read settings (all, or by name / prefix such as ch1, trig, sg)",
		Example: `  openscope get
  openscope get trig
  openscope get ch1.vdiv sg.freq --json`,
		RunE: func(cmd *cobra.Command, args []string) error {
			d, err := openDevice()
			if err != nil {
				return err
			}
			defer d.Close()
			st, err := d.State()
			if err != nil {
				return err
			}
			var sel []params.Param
			if len(args) == 0 {
				sel = params.All
			} else {
				for _, a := range args {
					m := params.Match(a)
					if len(m) == 0 {
						return fmt.Errorf("no setting matches %q (see `openscope params`)", a)
					}
					sel = append(sel, m...)
				}
			}
			if flagJSON {
				out := map[string]any{}
				for _, p := range sel {
					if v, ok := st.Get(p.Key); ok {
						out[p.Name] = p.JSONValue(v)
					}
				}
				return printJSON(out)
			}
			printState(st, sel, all)
			if len(st.Unknown) > 0 && len(args) == 0 {
				var ks []string
				for k := range st.Unknown {
					ks = append(ks, fmt.Sprintf("0x%02X", k))
				}
				sort.Strings(ks)
				fmt.Printf("\nthe firmware also reported %d key(s) this tool does not know: %s (update openscope-cli)\n",
					len(ks), strings.Join(ks, " "))
			}
			return nil
		},
	}
	c.Flags().BoolVar(&all, "all", false, "also list settings this firmware does not report")
	return c
}

func printState(st proto.State, sel []params.Param, all bool) {
	section := ""
	for _, p := range sel {
		v, ok := st.Get(p.Key)
		if !ok && !all {
			continue
		}
		if p.Section != section {
			if section != "" {
				fmt.Println()
			}
			section = p.Section
			fmt.Println("[" + section + "]")
		}
		val := "(not reported by this firmware)"
		if ok {
			val = p.Format(v)
			val += derived(st, p)
		}
		ro := ""
		if !p.Writable() {
			ro = "  (read-only)"
		}
		fmt.Printf("  %-18s %s%s\n", p.Name, val, ro)
	}
}

// derived adds what a reader needs to make sense of a raw number.
func derived(st proto.State, p params.Param) string {
	switch p.Key {
	case proto.KeyTimebase:
		rate := float64(st.Int(proto.KeySampleRate, 0))
		if rate <= 0 {
			return "  (no trustworthy rate: --/div)"
		}
		mark := ""
		if st.Int(proto.KeyRateTier, 0) == 1 {
			mark = "~"
		}
		return fmt.Sprintf("  (%s%s/div)", mark, params.FormatSeconds(params.SecondsPerDiv(rate)))
	case proto.KeyTrigLevel:
		if v, ok := st.Get(proto.KeyTrigVolts); ok {
			return fmt.Sprintf("  (%s at the probe tip)", params.SignedVolts(v.Float))
		}
		return "  (no volts on this range)"
	case proto.KeyCh(0, proto.KeyChPosition), proto.KeyCh(1, proto.KeyChPosition):
		return "  (" + params.PositionText(st.Int(p.Key, 0)) + ")"
	case proto.KeyCh(0, proto.KeyChUVPerDiv), proto.KeyCh(1, proto.KeyChUVPerDiv):
		uv := st.Int(p.Key, 0)
		if uv == 0 {
			return "  (this range has no measured volts/div)"
		}
		return fmt.Sprintf("  (%s/div at the BNC)", params.FormatVolts(float64(uv)/1e6))
	}
	return ""
}

func setCmd() *cobra.Command {
	var autoSwitch bool
	c := &cobra.Command{
		Use:   "set name value [name value ...]",
		Short: "Write settings; prints what the device reads back",
		Long: `Write one or more settings. Every value is parsed before anything is sent, and
each write is answered with the device's state read back, so a value the
device clamped or refused shows up as such. A "mode" pair is applied first.

Settings that drive hardware need their mode (ch1.vdiv needs scope, sg.freq
needs siggen, meter.function needs meter); --switch changes mode as needed.

Flags go before the settings, so negative values need no escaping.`,
		Example: `  openscope set trig.mode normal trig.level 20
  openscope set mode siggen sg.wave square sg.freq 1k sg.amp 2.5
  openscope set --switch meter.function ohm
  openscope set ch1.position -65 trig.level -20`,
		Args: func(cmd *cobra.Command, args []string) error {
			if len(args) == 0 || len(args)%2 != 0 {
				return errors.New("need name value pairs")
			}
			return nil
		},
		RunE: func(cmd *cobra.Command, args []string) error {
			type write struct {
				p   params.Param
				raw string
				num float64
			}
			var writes []write
			mode := -1
			for i := 0; i < len(args); i += 2 {
				name, raw := args[i], args[i+1]
				if strings.EqualFold(name, "mode") {
					m, err := proto.ModeByName(raw)
					if err != nil {
						return err
					}
					mode = int(m)
					continue
				}
				p, ok := params.Find(name)
				if !ok {
					return fmt.Errorf("unknown setting %q (see `openscope params`)", name)
				}
				if !p.Writable() {
					return fmt.Errorf("%s is read-only", p.Name)
				}
				num, err := p.Parse(raw)
				if err != nil {
					return err
				}
				writes = append(writes, write{p, raw, num})
			}

			d, err := openDevice()
			if err != nil {
				return err
			}
			defer d.Close()

			results := map[string]any{}
			cur := -1
			if mode >= 0 {
				st, err := d.SetMode(byte(mode))
				if err != nil {
					return fmt.Errorf("mode %s: %w", proto.ModeName(mode), err)
				}
				cur = st.Int(proto.KeyMode, -1)
				results["mode"] = proto.ModeName(cur)
				if !flagJSON {
					fmt.Printf("%-18s %s\n", "mode", proto.ModeName(cur))
				}
			}
			for _, w := range writes {
				if w.p.NeedMode != "" && autoSwitch {
					if cur < 0 {
						st, err := d.State()
						if err != nil {
							return err
						}
						cur = st.Int(proto.KeyMode, -1)
					}
					if proto.ModeName(cur) != w.p.NeedMode {
						m, _ := proto.ModeByName(w.p.NeedMode)
						st, err := d.SetMode(m)
						if err != nil {
							return fmt.Errorf("switching to %s for %s: %w", w.p.NeedMode, w.p.Name, err)
						}
						cur = st.Int(proto.KeyMode, -1)
						if !flagJSON {
							fmt.Printf("%-18s %s (for %s)\n", "mode", proto.ModeName(cur), w.p.Name)
						}
					}
				}
				st, err := d.SetParam(w.p.Key, w.num)
				if err != nil {
					return writeError(w.p, cur, err)
				}
				cur = st.Int(proto.KeyMode, cur)
				v, ok := st.Get(w.p.Key)
				if !ok {
					return fmt.Errorf("%s: the device took the write but does not report the key", w.p.Name)
				}
				results[w.p.Name] = w.p.JSONValue(v)
				if !flagJSON {
					note := ""
					if v.Number() != float64(float32(w.num)) && v.Number() != w.num {
						note = fmt.Sprintf("  (asked %s; the device has %s)", w.raw, w.p.Format(v))
					}
					fmt.Printf("%-18s %s%s\n", w.p.Name, w.p.Format(v), note)
				}
			}
			if flagJSON {
				return printJSON(results)
			}
			return nil
		},
	}
	c.Flags().BoolVar(&autoSwitch, "switch", false, "switch the device to the mode a setting needs")
	// Flags end at the first setting name, so a negative value
	// (trig.level -20, ch1.position -65) is a value, not a shorthand flag.
	c.Flags().SetInterspersed(false)
	return c
}

func writeError(p params.Param, mode int, err error) error {
	var nak *proto.NakError
	if errors.As(err, &nak) && nak.Code == proto.ErrUnsupportedInMode && p.NeedMode != "" {
		return fmt.Errorf("%s needs %s mode (the device is in %s): run `openscope mode %s` first, or use --switch",
			p.Name, p.NeedMode, proto.ModeName(mode), p.NeedMode)
	}
	var mh *device.MayHaveActedError
	if errors.As(err, &mh) {
		return fmt.Errorf("%s: %w; check with `openscope get %s`", p.Name, err, p.Name)
	}
	return fmt.Errorf("%s: %w", p.Name, err)
}

func paramsCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "params",
		Short: "List every setting name, its values and what it needs",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			if flagJSON {
				type row struct {
					Name     string   `json:"name"`
					Writable bool     `json:"writable"`
					Values   []string `json:"values,omitempty"`
					Unit     string   `json:"unit,omitempty"`
					NeedMode string   `json:"needs_mode,omitempty"`
					Help     string   `json:"help,omitempty"`
				}
				var rows []row
				for _, p := range params.All {
					rows = append(rows, row{p.Name, p.Writable(), valuesOf(p), p.Unit, p.NeedMode, p.Help})
				}
				return printJSON(rows)
			}
			section := ""
			for _, p := range params.All {
				if p.Section != section {
					section = p.Section
					fmt.Println("\n[" + section + "]")
				}
				vals := strings.Join(valuesOf(p), "|")
				if p.Unit != "" {
					vals += " " + p.Unit
				}
				extra := []string{}
				if !p.Writable() {
					extra = append(extra, "read-only")
				}
				if p.NeedMode != "" {
					extra = append(extra, "needs "+p.NeedMode+" mode")
				}
				if p.Help != "" {
					extra = append(extra, p.Help)
				}
				fmt.Printf("  %-18s %-40s %s\n", p.Name, vals, strings.Join(extra, "; "))
			}
			return nil
		},
	}
}

func valuesOf(p params.Param) []string {
	switch p.Kind {
	case params.Enum:
		return p.Enum
	case params.Bool:
		return []string{"on", "off"}
	case params.Hex:
		return []string{"0xNN"}
	case params.Float:
		return []string{"number (1k, 2.5, 100m)"}
	}
	return []string{"integer"}
}
