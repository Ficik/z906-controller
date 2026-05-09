# z906-controller

A Go service that talks to a [Logitech Z906](https://www.logitech.com/) 5.1
speaker system over its console serial port. It runs as a daemon that owns
the serial device and exposes:

- an **HTTP API** on a TCP listener (for Home Assistant et al.)
- a **Unix socket** speaking the same HTTP API (for the local CLI)
- a **self-contained web UI** at the HTTP root, dark-themed
- optional **GPIO control** of the console-enable line, giving real hardware
  power on/off

It's tested on a Raspberry Pi 2B against a Z906 with no console connected.

## Layout

- `pkg/z906` — importable library: protocol constants, status frame parser,
  serial client.
- `cmd/z906d` — daemon binary.
- `cmd/z906ctl` — CLI client (talks to the daemon via Unix socket).
- `internal/daemon` — daemon internals (HTTP, GPIO, embedded web UI).
- `packaging/z906d.service` — systemd unit.

## Hardware

3.3V TTL serial on the DE-15 console connector. Pin 15 must be tied low for
the unit to accept commands. Settings: 57600 baud, 8 data, **odd** parity,
1 stop. No level shifter needed when wired to a Pi (3.3V on both sides).

### Wiring to a Raspberry Pi (tested on a Pi 2B)

The DE-15 male connector on the Z906 main board, viewed from the front:

| DE-15 pin | Function          | Pi GPIO header (40-pin)            |
|-----------|-------------------|------------------------------------|
| 3 or 6    | GND               | any GND, e.g. **pin 6**            |
| 12        | TX (Z906 → Pi)    | **pin 10** (GPIO15 / RXD)          |
| 13        | RX (Pi → Z906)    | **pin 8**  (GPIO14 / TXD)          |
| 15        | Console Enable    | **same GND** as pin 3/6 *(or a Pi GPIO — see below)* |

Notes:
- Cross TX↔RX. Z906 TX (pin 12) → Pi **RX** (pin 10) and vice-versa.
- Tie DE-15 pin 15 low or the unit ignores serial commands.
- DE-15 pin 11 carries 3.3V @ 250 mA from the Z906. **Don't** wire it to
  the Pi — back-feeding the 3.3V rail is a bad idea.
- Sanity check on the bench: with the cable attached and pin 15 grounded,
  pin 11 should read 3.3V to GND, and pins 12/13 should sit at ~3.3V (idle
  high, weak internal pull-ups). If pin 11 reads 0V or floats your DE-15
  pin numbering is mirrored.

ASCII summary (basic wiring):

    Pi pin  6 (GND) ──┬── DE-15 pin 3 (GND)
                     └── DE-15 pin 15 (Console Enable)
    Pi pin  8 (TXD) ──── DE-15 pin 13 (RX)
    Pi pin 10 (RXD) ──── DE-15 pin 12 (TX)

#### Optional: console-enable on a GPIO (hardware power on/off)

If instead of grounding DE-15 pin 15 directly you wire it to a Pi GPIO,
the daemon drives that pin: low = console connected = amp on, high =
console released = amp off (speakers de-energise). This gives you a real
hardware power switch through the API + a smarter wake-up sequence.

Recommended: use **Pi header pin 7** — no peripheral conflict, in reach of
a 5-pin Dupont. Pi header pin 7 is **BCM GPIO 4**; the kernel
`/dev/gpiochip0` API uses BCM numbering, not the WiringPi numbers some
diagrams show. So the flag is `--enable-gpio=4`. Run `gpioinfo gpiochip0`
to confirm any other line. The user running the daemon needs to be in the
`gpio` group (Pi OS sets the udev rules for you).

### Raspberry Pi OS configuration

Free the GPIO UART from the kernel: `sudo raspi-config` → *Interface
Options* → *Serial Port*:
- "Login shell over serial?" → **No**
- "Serial port hardware enabled?" → **Yes**

Reboot. `/dev/ttyAMA0` is the PL011 hardware UART on GPIO14/15 (Pi 2B has
no Bluetooth so there's no contention). Add the daemon's user to
`dialout`: `sudo usermod -aG dialout $USER`.

## Build

```
make build              # host (linux/amd64) → bin/z906d, bin/z906ctl
make build-pi32         # Raspberry Pi OS 32-bit (Pi 2B and others on ARMv7)
make build-pi64         # Raspberry Pi OS 64-bit (Pi 3/4/5 on aarch64)
sudo make install
```

The Pi binaries are statically linked (`CGO_ENABLED=0`), so just `scp` them
across.

## Run as a service

```
sudo useradd --system --no-create-home --shell /usr/sbin/nologin z906
sudo usermod -aG dialout,gpio z906
sudo systemctl daemon-reload
sudo systemctl enable --now z906d
```

The unit listens on `127.0.0.1:8086` and `/run/z906d/z906d.sock` by
default. Edit the unit (or use a drop-in) for different bindings — e.g.
`--http=0.0.0.0:8086` so Home Assistant on another host can reach it (put
it behind a reverse proxy if you do).

## Daemon flags

| Flag                | Default                       | Notes |
|---------------------|-------------------------------|-------|
| `--device`          | `/dev/ttyAMA0`                | Serial device. `/dev/ttyUSB0` for a USB adapter. |
| `--http`            | `:8086`                       | TCP listen address; empty disables. |
| `--socket`          | `/run/z906d/z906d.sock`       | Unix socket path; empty disables. |
| `--poll`            | `2s`                          | Status poll interval. |
| `--timeout`         | `1s`                          | Serial read timeout. |
| `--enable-gpio`     | `0` (off)                     | BCM GPIO line for DE-15 pin 15. |
| `--default-effect`  | `3d`                          | Effect asserted on power-on (`3d`/`2.1`/`4.1`/`none`). |
| `--mqtt-broker`     | (off)                         | MQTT broker URL (e.g. `tcp://192.168.1.10:1883`). Empty disables. |
| `--mqtt-user`       | (none)                        | MQTT username. |
| `--mqtt-pass`       | (none)                        | MQTT password. |
| `--mqtt-topic`      | `z906`                        | Base topic (state under `<base>/state`, commands under `<base>/cmd/...`). |
| `--trace`           | off                           | Log every TX/RX byte at debug level. |
| `-v`                | off                           | Debug-level logging. |

All flag values can also be supplied via env vars (`Z906_DEVICE`,
`Z906_HTTP`, `Z906_SOCKET`, `Z906_DEFAULT_EFFECT`, `Z906_MQTT_BROKER`,
`Z906_MQTT_USER`, `Z906_MQTT_PASS`, `Z906_MQTT_TOPIC`).

## CLI

```
z906ctl status                  # human-readable summary
z906ctl status --raw            # also dump the wire frame as hex
z906ctl --json status           # raw daemon JSON, pipe to jq
z906ctl power on|off            # uses GPIO + multi-byte sequence if --enable-gpio
z906ctl mute on|off             # display flag only — see "Mute" below
z906ctl input aux               # also: 1..5, rca, optical-1, optical-2, coaxial, trs
z906ctl effect 4.1              # 3d | 2.1 | 4.1 | none — applies to current input
z906ctl volume main 25          # absolute 0..43
z906ctl volume main +1          # relative
z906ctl volume sub  -2
z906ctl temp                    # main sensor reading
z906ctl raw 38                  # send a raw single-byte command (debugging)
z906ctl refresh                 # force an immediate status fetch
```

`--socket=/path/to/sock` overrides the default if the daemon listens
elsewhere. `--json` is honored on every subcommand and emits the
unmodified daemon response (pretty-printed for readability).

## Web UI

Self-contained HTML/JS at the HTTP root (e.g. <http://your-pi:8086/>).
Dark grey panels, Z906-orange accents, responsive down to phone width.
The UI is embedded into the binary at compile time via `go:embed` — no
separate asset path to deploy.

Features:
- Power on/off (drives GPIO + sends wake/save sequences if `--enable-gpio`
  is set; falls back to single-byte `0x11`/`0x10` otherwise).
- Input selector (TRS 5.1, RCA 2.0, Optical 1+2, Coaxial, AUX).
- DSP effect selector (3D / 2.1 / 4.1 / None) for the current input.
- Per-channel volume sliders with ± fine-tune buttons.
- Signal status, standby, auto-standby, mute flag, temperature.
- Distinguishes "amp off via GPIO" from "no link"; greys out non-power
  controls when the amp is off.

## HTTP API

| Method | Path           | Body                                                  |
|--------|----------------|-------------------------------------------------------|
| GET    | /api/status    | —                                                     |
| POST   | /api/refresh   | —                                                     |
| GET    | /api/temp      | —                                                     |
| POST   | /api/power     | `{"on": true}`                                        |
| POST   | /api/mute      | `{"on": true}`                                        |
| POST   | /api/input     | `{"input": "aux"}`                                    |
| POST   | /api/effect    | `{"effect": "4.1"}`                                   |
| POST   | /api/volume    | `{"channel":"main","level":25}` or `{"delta":+1}`     |
| POST   | /api/raw       | `{"hex":"38"}`                                        |

All mutating endpoints respond with the freshly refreshed status JSON. The
status response includes `console_enabled` when the daemon manages a GPIO.

## Home Assistant via MQTT (recommended)

If you point the daemon at the same MQTT broker your Home Assistant talks
to, HA will discover all the entities automatically — no YAML, no
template sensors. Mosquitto add-on or any other broker works.

```
z906d ... --mqtt-broker=tcp://192.168.1.10:1883 --mqtt-user=... --mqtt-pass=...
```

What HA materialises (under a single "Logitech Z906" device):

- `switch.z906_power` — drives `/api/power` (uses GPIO + multi-byte wake
  sequence if `--enable-gpio` is set).
- `switch.z906_mute_flag` — display flag only (see quirks).
- `select.z906_input` — TRS 5.1 / RCA 2.0 / Optical 1 / Optical 2 / Coaxial / AUX.
- `select.z906_effect` — 3D / 2.1 / 4.1 / NONE for the current input.
- `number.z906_volume_main`, `_rear`, `_center`, `_sub` — sliders, range 0..43.
- `sensor.z906_temperature` — main sensor, °C.
- `binary_sensor.z906_standby` — true when amp is in standby.

Topics (default base `z906`):

| Topic                    | Direction | Notes                                              |
|--------------------------|-----------|----------------------------------------------------|
| `z906/state`             | daemon→   | Full status JSON, retained, used by all entities.  |
| `z906/availability`      | daemon→   | `online` / `offline` (LWT).                        |
| `z906/sensor/temp`       | daemon→   | Periodic temperature value.                        |
| `z906/cmd/power`         | →daemon   | `on` / `off`.                                      |
| `z906/cmd/mute`          | →daemon   | `on` / `off`.                                      |
| `z906/cmd/input`         | →daemon   | `1`..`5`, `aux`, or human form (`Optical 1`).      |
| `z906/cmd/effect`        | →daemon   | `3d` / `2.1` / `4.1` / `none`.                     |
| `z906/cmd/volume/<ch>`   | →daemon   | `<ch>` ∈ main/rear/center/sub, value 0..43 or ±N.  |

The discovery configs are published to `homeassistant/<component>/z906/<entity>/config`
on connect, retained, so HA picks them up immediately and after restarts.

### Home Assistant via REST (without MQTT)

```yaml
rest_command:
  z906_mute:
    url: http://127.0.0.1:8086/api/mute
    method: post
    content_type: application/json
    payload: '{"on": {{ on }}}'

sensor:
  - platform: rest
    name: Z906
    resource: http://127.0.0.1:8086/api/status
    value_template: "{{ value_json.status.current_input }}"
    json_attributes_path: "$.status"
    json_attributes:
      - main_level
      - sub_level
      - standby
      - signal_status
```

## Notes & quirks

- **Volume range is 0–43**, not 0–255. The amp silently ignores anything
  above 43.
- **`/api/mute` (`0x38`/`0x39`) only flips the display flag**; it does not
  actually attenuate audio. The original console "mutes" by sending
  many `0x09` (volume-down) bytes and stashing the level. We don't do that
  yet — patches welcome.
- **Power on with `--enable-gpio`**: drives the line low, then retries the
  multi-byte wake sequence (`11 11 / <effect> / 39 38 30 39`) until the
  amp answers `GET_STATUS` (up to ~8 s). The XX effect byte and a
  belt-and-braces re-assert use the value from `--default-effect`.
- **Volumes/effects survive a daemon restart** because `z906d` issues
  `EEPROM_SAVE` (`0x36`) on graceful shutdown. EEPROM has finite write
  cycles, so we only do this on shutdown — not on every change.
- **Status frame length is variable**: we read the length byte (idx 2) at
  runtime instead of hardcoding 23. Some firmwares emit 24 bytes
  (payload `0x14`); the original Arduino libs deadlock on those.
- The daemon polls every 2 s and serves cached status. Polling pauses
  while the GPIO says the amp is off, so the log doesn't fill with
  timeouts.

## Credits

Three prior projects made this one possible. The wire-level protocol here
is the union of what they each documented:

- [zarpli/Logitech-Z906](https://github.com/zarpli/Logitech-Z906) —
  the original Arduino library that kicked everything off. Most of the
  command and status-byte names in `pkg/z906/protocol.go` come from here.
- [tomwhitwell/IoT-Logitech-Z906](https://github.com/tomwhitwell/IoT-Logitech-Z906)
  (or whichever fork you found — there are several) — added the
  variable-length status frame handling, the `MAX_VOL=43` discovery, the
  pre-write `flush()` deadtime, and the input-with-effect sequencing.
- [nomis/logitech-z906](https://github.com/nomis/logitech-z906) — a
  protocol-only repo with detailed RST docs covering the multi-byte
  power-on/off sequences, the canonical 24-byte status layout (mute flag
  at idx 8, auto-standby at idx 22), GET_TEMP echo behaviour, and the
  signal-status / decode-state encodings. The most authoritative of the
  three for protocol detail.

If you're hacking on the protocol yourself, start with that third repo.


