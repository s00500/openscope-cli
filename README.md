# openscope-cli

A command-line tool for the FNIRSI 2C53T running
[OpenScope](https://github.com/DavidClawson/OpenScope-2C53T) firmware. It
switches modes, reads and writes every setting, logs the multimeter, grabs scope
captures, and shows a live scope view in the terminal or in a browser.

![openscope web in scope mode: live CH1 and CH2 traces with the trigger level, measurements and controls](docs/screenshots/web-scope.png)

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
openscope web --open
openscope screenshot
```

## Firmware requirements

| Feature | Needs |
|---|---|
| `info`, `meter`, `capture`, `press` | PR #41 + #47 (binary protocol, `GET_WAVEFORM`) |
| `mode`, `get`, `set`, `action`, keys in `live`, `web` | the M6 control surface (`feat/remote-control`, stacked on #47) |
| `screenshot` | any OpenScope build with `screen dumpbin`; pausing RUN for it needs the M6 surface |
| `shell` | any OpenScope build (the plain debug shell) |
| trigger level in volts, absolute volts, `chN.position` | `feat/remote-control` with the `trig.volts`, `chN.zero` and `chN.position` keys (2026-11-27); older builds show the level, the code and counts |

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
| `info` | Firmware build, protocol version, mode, power (USB, or the battery level on battery), capture state, USB health, whether remote control is available |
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
| `web` | The instrument in a browser: live scope, meter with a reading log, generator, every setting, the device's screen and keys (`--addr`, `--open`) |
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

### Web UI

`openscope web` serves the instrument at http://localhost:8053/. The page
follows the device's mode:

- **Scope**: the live trace placed as the LCD places it (true scale or autofit as
  the device's graticule says; each channel's 0 V on the middle line, or in the
  middle of its half when both are on), a 0 V tab per channel, the trigger level (in volts at the
  probe tip where the firmware reports them) and trigger point, measurements per
  channel, a hover readout (time from the trigger, and volts or counts), and
  controls for run/stop, time/div, the trigger and both channels, including
  their position (half a division per press, as MOVE > Position). The live
  view's keys work here too (`x` picks the channel for the arrow keys, Shift with
  them moves its position); press `?` for the list. "Save capture" downloads the capture on screen as CSV, in the
  same columns as `capture --out`.
- **Meter**: the reading as the LCD shows it, its flags, a chart, function and
  hold/relative keys, and a log of every reading you can save as CSV (the same
  columns as `meter --log`).

  ![Meter mode: continuity reading OL with function keys and the reading log](docs/screenshots/web-meter.png)

- **Generator**: waveform, frequency, amplitude, duty and output.

  ![Generator mode: an exponential fall at 1000 Hz, 3 V, with the waveform picker](docs/screenshots/web-generator.png)

- Under every mode: a screenshot of the device's screen, its keys (one press
  each), and a table of every setting with an editor for each writable one.

  ![The device's LCD captured in the page, next to its keys](docs/screenshots/web-device.png)

  ![The table of every setting, each writable one with its editor](docs/screenshots/web-settings.png)

It works like the live view: the server holds the port, polls the small STATE
reply, fetches a capture only when the capture generation moves, and leaves the
device alone while no page is open. Clicks add up while a write is on the wire
(an amber light blinks on its way), and every key lights from the state the
device reads back. Any number of tabs can watch at once. The server waits for
the scope if it is not plugged in yet and follows it through a replug.

The server listens on localhost only and refuses requests a page on another
site could make through your browser (foreign host names, cross-origin and
non-JSON writes). `--addr 0.0.0.0:8053` serves the network, for a tablet at the
bench; there is no login, so anyone who can reach the port can change the
scope's settings.

### The CLI while `web` or `live` runs

`openscope web` and `openscope live` hold the serial port while they run (the
protocol has no request ids, so the port is opened exclusively). Every other
command then sends its requests through them instead, without being asked:
`get`, `set`, `mode`, `meter --watch`, `capture`, `screenshot`, `press`,
`action`, `shell` and `info` all work as usual. So an agent can drive the scope
from the command line while you watch it in the browser:

```
openscope web --open          # terminal 1, or the browser on the bench
openscope set trig.level 20   # terminal 2, or an agent
openscope capture --frames 5 --out run.csv
```

- The owner runs these requests between its own polls, so nothing ever
  interleaves on the wire. Each write shows up in the page as a result line
  tagged `cli:` (and in the live view's status line), with the state the device
  read back.
- `openscope info` adds a `via` row naming the process the command went
  through.
- A second `web` or `live` is refused with the address of the first.
- `--direct` opens the port anyway (and fails while an owner holds it).
  `--port` naming a different device than the owner's also opens it directly.
- The owner listens on a Unix socket in your cache directory
  (`~/Library/Caches/openscope/openscope.sock` on macOS,
  `~/.cache/openscope/openscope.sock` on Linux), readable by you only;
  `OPENSCOPE_SOCKET` picks another path. A sandboxed agent needs that path
  allowed (in Claude Code: `sandbox.network.allowUnixSockets`). A socket left
  behind by an owner that crashed is ignored and replaced.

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

- Volts appear only for ranges with a bench-measured gain. Absolute volts (the
  trigger level, a mean, a cursor) also need the channel's zero, which the
  firmware reports per range since EXP-89; without it volts are amplitudes
  (Vpp) only. Other ranges show ADC counts.
- Hertz and s/div appear only when the timebase code in force has a measured
  sample rate, and the display and hardware agree on the code.
- `~` marks provisional values, as on the LCD.
- The battery level appears only on battery power. While USB powers the
  scope, the firmware cannot measure the cell (its pin reads the supply), and
  the level it keeps is from before USB came on, so the page and `info` say
  "USB" instead.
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
- `internal/web` the browser UI: the same single owner of the port, Server-Sent
  Events out to every page, small JSON writes in, and the page itself (plain
  HTML, CSS and JS embedded in the binary, no build step).
- `internal/broker` sharing the scope: the owner (web or live) serves the
  device calls of other openscope processes over a private Unix socket and runs
  them on its worker; the client side is a `device.Scope`, so commands use it
  like the port. Errors keep their kinds across the socket (a NAK stays a NAK,
  "may have acted" stays that), so commands behave the same either way.
