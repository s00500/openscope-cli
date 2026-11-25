# openscope-cli

A command-line tool for the FNIRSI 2C53T running
[OpenScope](https://github.com/DavidClawson/OpenScope-2C53T) firmware. It
switches modes, reads and writes every setting, logs the multimeter, grabs scope
captures, and shows a live scope view in the terminal.

It speaks the OpenScope remote protocol (issue #10): binary frames on the same
USB serial port as the ASCII debug shell.

```
openscope info
openscope mode siggen
openscope set sg.wave square sg.freq 1k sg.amp 2.5
openscope set --switch ch1.vdiv 6 trig.mode normal trig.level 20
openscope get trig
openscope meter --log dmm.csv
openscope capture --frames 10 --out run.csv
openscope live
openscope screenshot
```

## Firmware requirements

| Feature | Needs |
|---|---|
| `info`, `meter`, `capture`, `press` | PR #41 + #47 (binary protocol, `GET_WAVEFORM`) |
| `mode`, `get`, `set`, `action`, keys in `live` | the M6 control surface (`feat/remote-control`, stacked on #47) |
| `screenshot` | any OpenScope build with `screen dumpbin`; pausing RUN for it needs the M6 surface |
| `shell` | any OpenScope build (the plain debug shell) |

On older firmware, `openscope info` says the binary protocol did not answer and
`openscope shell version` still shows what is running.

## Build

```
go build -o openscope .
go test ./...
```

Go 1.25 or newer. The serial port is found by USB id `2E3C:5740` (the Artery
virtual COM port); pass `--port /dev/cu.usbmodem...` to pick one.

## Commands

| Command | What it does |
|---|---|
| `ports` | List candidate ports (by USB id) |
| `info` | Firmware build, protocol version, mode, battery, capture state, USB health, whether remote control is available |
| `mode [name]` | Show or switch the mode: `scope`, `meter`, `siggen`, `settings` |
| `get [name\|prefix ...]` | Read settings: all, or `trig`, `ch1`, `sg`, `sg.freq` and so on. `--json` for scripts |
| `set name value ...` | Write settings. Every value is parsed before anything is sent; each reply is the device state read back, so a clamp or refusal is shown. `--switch` changes to the mode a setting needs |
| `params` | Every setting with its values, unit, the mode it needs, and whether it is read-only |
| `press button [n]` | Inject button presses (POWER is refused, as the firmware does) |
| `action meter-reset\|save` | Clear meter min/max/avg, or commit settings to flash now |
| `meter` | One reading, `--watch`, or `--log file.csv` (raw BCD logged next to the value) |
| `capture` | Capture summaries, or samples to `--out file.csv` / `file.json` |
| `screenshot [file\|dir]` | Save the LCD as a PNG (`--scale`, `--region x,y,w,h`) |
| `live` | Full-screen live view; press `?` for keys |
| `shell [cmd]` | Debug-shell commands on the same port, interactive without arguments |

### Values

Enums take their name or index (`trig.mode normal`, `theme night-red`), booleans
take `on/off/1/0`, floats take SI suffixes (`sg.freq 2.5k`, `sg.offset -250m`),
the timebase takes its hex code (`timebase 0x10`). `openscope params` lists them
all.

### Live view keys

| Key | Action |
|---|---|
| space | RUN / STOP |
| ← → | time/div shorter / longer (the device's LEFT/RIGHT) |
| ↑ ↓ | V/div larger / smaller on the selected channel (the device's UP/DOWN) |
| tab | select CH1 / CH2 |
| 1 2 | channel on / off |
| c, p | coupling DC/AC, probe x1/x10 of the selected channel |
| t, e, s | trigger mode, edge, source |
| [ ] | trigger level -5 / +5 |
| m | switch the device to scope mode |
| S | save a screenshot of the device (`--shots dir`) |
| + - | show 10 / 20 / 28 divisions (host view only) |
| z | vertical autofit (host view only) |
| f | freeze fetching (host view only) |
| q | quit |

Presses add up: tapping → three times moves the timebase three codes even
though each write takes the device a moment. Only one write per setting is on
the wire; presses made meanwhile retarget it. The header shows where a setting
is heading (`→ 0x12…`), and a capture taken at the old timebase or range stays
dimmed, marked "previous setting", until a new one arrives.

### Screenshots

`openscope screenshot` saves what the LCD shows. It comes from the firmware's
LCD shadow (`screen dumpbin`), so colours are rounded to its 16-colour
palette. Every capture is CRC-checked; a corrupt transfer is never saved. A
running trace redraws during the transfer and tears the capture, so on a
running scope the command pauses RUN for the moment of the capture and
restarts it. `--no-hold` never touches the device, `--torn` saves a torn
capture anyway.

## What the numbers mean

The tool shows only what the instrument can back:

- Volts appear only for ranges with a bench-measured gain, and only as amplitudes
  (Vpp): the zero point is not calibrated. Other ranges show ADC counts.
- Hertz and s/div appear only when the timebase code in force has a measured
  sample rate, and the display and hardware agree on the code.
- `~` marks provisional values, as on the LCD.
- The device never sends its demo trace; with no real capture the live view
  says so instead of drawing one.

The gains and rates were measured on the project's bench unit #1, not on yours.

## How it works

- `internal/proto` framing, decoder and payload codecs. Its tests run against
  frames produced by the real firmware encoder (`testdata/golden.c` compiles
  `esp_comm.c` from the firmware tree; regenerate `firmware_frames.txt` with it
  when the protocol changes).
- `internal/link` port discovery and reopen-on-loss (IAP flash, reboot, and the
  firmware's CDC self-heal all look like a replug).
- `internal/device` one request, one answer. Queries are re-sent once after a
  replug. Writes are re-sent only if their bytes provably never left; otherwise
  the error says the write may already have acted.
- `internal/params` setting names, parsing and formatting.
- `internal/tui` the live view. One goroutine owns the port, polls the small
  STATE reply and fetches 2 KB waveforms only when the capture generation moves.
