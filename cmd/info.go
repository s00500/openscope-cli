package cmd

import (
	"errors"
	"fmt"
	"time"

	"github.com/spf13/cobra"

	"github.com/s00500/openscope-cli/internal/link"
	"github.com/s00500/openscope-cli/internal/proto"
)

func portsCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "ports",
		Short: "List candidate OpenScope serial ports",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			ports, warn := link.Candidates()
			if flagJSON {
				return printJSON(ports)
			}
			if warn != nil {
				fmt.Println("warning:", warn)
			}
			if len(ports) == 0 {
				return fmt.Errorf("%w on %s", link.ErrNoDevice, link.LookedWhere())
			}
			for i, p := range ports {
				mark := " "
				if i == 0 {
					mark = "*"
				}
				id := "matched " + link.LookedWhere()
				if !p.ByID {
					id = "name glob only, identity unverified"
				}
				fmt.Printf("%s %s  %s  %s\n", mark, p.Name, p.Serial, id)
			}
			fmt.Println("(* = the port used without --port)")
			return nil
		},
	}
}

func infoCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "info",
		Short: "Firmware version, mode, power and whether remote control is available",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			d, err := openDevice()
			if err != nil {
				return err
			}
			defer d.Close()
			st, err := d.ReadStatus()
			if err != nil {
				return err
			}
			_, serr := d.State()
			control := "available"
			var nak *proto.NakError
			if serr != nil {
				if errors.As(serr, &nak) && nak.Code == proto.ErrUnknownCmd {
					control = "not in this firmware (no GET_STATE): info, meter, capture, press and shell still work"
				} else {
					control = "error: " + serr.Error()
				}
			}
			if flagJSON {
				out := map[string]any{"port": d.Port(), "status": st, "power": st.Power(), "remote_control": control}
				if v := via(d); v != "" {
					out["via"] = v
				}
				return printJSON(out)
			}
			power := "battery, not measured yet"
			if pct, mv, ok := st.Battery(); ok {
				power = fmt.Sprintf("battery %d%%  %d mV", pct, mv)
			}
			if st.OnUSB() {
				power = "USB (the battery is not measured while USB powers the scope)"
			}
			if st.BatteryCritical() {
				power += "  battery CRITICAL"
			}
			capture := "none yet"
			if st.CaptureReady() {
				capture = "ready"
			}
			rows := [][2]string{
				{"port", d.Port()},
				{"firmware", st.FWVersion},
				{"protocol", fmt.Sprintf("v%d", st.ProtoVersion)},
				{"mode", st.ModeName()},
				{"power", power},
				{"capture", capture},
				{"uptime", (time.Duration(st.UptimeMS) * time.Millisecond).Round(time.Second).String()},
				{"usb", fmt.Sprintf("%d tx stalls, %d self-heals", st.USBTxStalls, st.USBHeals)},
				{"remote control", control},
			}
			if v := via(d); v != "" {
				rows = append(rows, [2]string{"via", v})
			}
			for _, r := range rows {
				fmt.Printf("%-15s %s\n", r[0], r[1])
			}
			return nil
		},
	}
}
