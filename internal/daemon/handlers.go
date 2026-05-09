package daemon

import (
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/sfifik/z906-controller/pkg/z906"
)

type statusResp struct {
	Status         *z906.Status `json:"status"`
	LastSeen       time.Time    `json:"last_seen"`
	StaleFor       string       `json:"stale_for,omitempty"`
	Error          string       `json:"last_error,omitempty"`
	ConsoleEnabled *bool        `json:"console_enabled,omitempty"` // nil if no GPIO control
}

func (d *Daemon) handleStatus(w http.ResponseWriter, r *http.Request) {
	st, seen, errStr := d.snapshot()
	resp := statusResp{Status: st, LastSeen: seen, Error: errStr}
	if !seen.IsZero() {
		resp.StaleFor = time.Since(seen).Round(time.Millisecond).String()
	}
	if d.enable != nil {
		on := d.enable.isOn()
		resp.ConsoleEnabled = &on
	}
	writeJSON(w, http.StatusOK, resp)
}

func (d *Daemon) handleRefresh(w http.ResponseWriter, r *http.Request) {
	d.refresh()
	d.handleStatus(w, r)
}

func (d *Daemon) handleTemp(w http.ResponseWriter, r *http.Request) {
	v, err := d.client.MainTemp()
	if err != nil {
		writeErr(w, http.StatusBadGateway, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"temp": v})
}

type onReq struct {
	On bool `json:"on"`
}

func decode(r *http.Request, into any) error {
	defer r.Body.Close()
	dec := json.NewDecoder(r.Body)
	dec.DisallowUnknownFields()
	if err := dec.Decode(into); err != nil {
		return fmt.Errorf("invalid JSON body: %w", err)
	}
	return nil
}

func (d *Daemon) handlePower(w http.ResponseWriter, r *http.Request) {
	var req onReq
	if err := decode(r, &req); err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}

	// Two paths: with the GPIO console-enable line wired up we drive that and
	// run the multi-byte power-on/off sequence. Without the GPIO we fall back
	// to the single-byte commands the Arduino libs use — works on some
	// firmwares, not all.
	if d.enable != nil {
		if req.On {
			if err := d.enable.set(true); err != nil {
				writeErr(w, http.StatusInternalServerError, err.Error())
				return
			}
			d.waitForAmp(r.Context())
		} else {
			_ = d.client.PowerOff() // best-effort — it might already be silent
			if err := d.enable.set(false); err != nil {
				writeErr(w, http.StatusInternalServerError, err.Error())
				return
			}
		}
	} else {
		cmd := z906.PwmOff
		if req.On {
			cmd = z906.PwmOn
		}
		if _, err := d.client.SendCommand(cmd); err != nil {
			writeErr(w, http.StatusBadGateway, err.Error())
			return
		}
	}
	d.refresh()
	d.handleStatus(w, r)
}

func (d *Daemon) handleMute(w http.ResponseWriter, r *http.Request) {
	var req onReq
	if err := decode(r, &req); err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	cmd := z906.MuteOff
	if req.On {
		cmd = z906.MuteOn
	}
	if _, err := d.client.SendCommand(cmd); err != nil {
		writeErr(w, http.StatusBadGateway, err.Error())
		return
	}
	d.refresh()
	d.handleStatus(w, r)
}

type inputReq struct {
	Input string `json:"input"`
}

func (d *Daemon) handleInput(w http.ResponseWriter, r *http.Request) {
	var req inputReq
	if err := decode(r, &req); err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	in, err := z906.ParseInput(strings.ToLower(req.Input))
	if err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	cmd, err := z906.CommandForInput(in)
	if err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	if _, err := d.client.SendCommand(cmd); err != nil {
		writeErr(w, http.StatusBadGateway, err.Error())
		return
	}
	// Sending just the input byte lets the amp's signal detector pick the
	// DSP routing, which often disengages whatever effect was visible in
	// the status frame. Re-assert the configured effect so the audio
	// actually matches what the UI shows.
	if effectCmd, ok := d.cachedEffectCommand(in); ok {
		time.Sleep(50 * time.Millisecond)
		_, _ = d.client.SendCommand(effectCmd)
	}
	d.refresh()
	d.handleStatus(w, r)
}

func (d *Daemon) cachedEffectCommand(in z906.Input) (byte, bool) {
	d.mu.RLock()
	defer d.mu.RUnlock()
	if d.status == nil {
		return 0, false
	}
	var fx z906.Effect
	switch in {
	case z906.Input1:
		fx = d.status.Effects.Input1
	case z906.Input2:
		fx = d.status.Effects.Input2
	case z906.Input3:
		fx = d.status.Effects.Input3
	case z906.Input4:
		fx = d.status.Effects.Input4
	case z906.Input5:
		fx = d.status.Effects.Input5
	case z906.InputAux:
		fx = d.status.Effects.Aux
	}
	if fx == "" {
		return 0, false
	}
	cmd, err := z906.CommandForEffect(fx)
	if err != nil {
		return 0, false
	}
	return cmd, true
}

type effectReq struct {
	Effect string `json:"effect"`
}

func (d *Daemon) handleEffect(w http.ResponseWriter, r *http.Request) {
	var req effectReq
	if err := decode(r, &req); err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	cmd, err := z906.CommandForEffect(z906.Effect(strings.ToLower(req.Effect)))
	if err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	if _, err := d.client.SendCommand(cmd); err != nil {
		writeErr(w, http.StatusBadGateway, err.Error())
		return
	}
	d.refresh()
	d.handleStatus(w, r)
}

type volumeReq struct {
	Channel string `json:"channel"`         // main, rear, center, sub
	Level   *int   `json:"level,omitempty"` // 0..255 absolute
	Delta   int    `json:"delta,omitempty"` // +1 / -1 (multiple steps allowed)
}

func (d *Daemon) handleVolume(w http.ResponseWriter, r *http.Request) {
	var req volumeReq
	if err := decode(r, &req); err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	ch := strings.ToLower(req.Channel)

	if req.Level != nil {
		idx, err := absoluteVolumeIndex(ch)
		if err != nil {
			writeErr(w, http.StatusBadRequest, err.Error())
			return
		}
		v := *req.Level
		if v < 0 || v > z906.MaxVolume {
			writeErr(w, http.StatusBadRequest, fmt.Sprintf("level must be 0..%d", z906.MaxVolume))
			return
		}
		if err := d.client.SetStatusByte(idx, byte(v)); err != nil {
			writeErr(w, http.StatusBadGateway, err.Error())
			return
		}
		d.refresh()
		d.handleStatus(w, r)
		return
	}

	if req.Delta != 0 {
		up, down, err := deltaVolumeCommands(ch)
		if err != nil {
			writeErr(w, http.StatusBadRequest, err.Error())
			return
		}
		cmd := up
		steps := req.Delta
		if steps < 0 {
			cmd = down
			steps = -steps
		}
		for i := 0; i < steps; i++ {
			if _, err := d.client.SendCommand(cmd); err != nil {
				writeErr(w, http.StatusBadGateway, err.Error())
				return
			}
		}
		d.refresh()
		d.handleStatus(w, r)
		return
	}

	writeErr(w, http.StatusBadRequest, "must supply either level or delta")
}

func absoluteVolumeIndex(channel string) (int, error) {
	switch channel {
	case "main":
		return z906.StatusMainLevel, nil
	case "rear":
		return z906.StatusReadLevel, nil
	case "center":
		return z906.StatusCenterLevel, nil
	case "sub":
		return z906.StatusSubLevel, nil
	}
	return 0, fmt.Errorf("unknown channel %q", channel)
}

func deltaVolumeCommands(channel string) (up, down byte, err error) {
	switch channel {
	case "main":
		return z906.LevelMainUp, z906.LevelMainDown, nil
	case "rear":
		return z906.LevelRearUp, z906.LevelRearDown, nil
	case "center":
		return z906.LevelCenterUp, z906.LevelCenterDown, nil
	case "sub":
		return z906.LevelSubUp, z906.LevelSubDown, nil
	}
	return 0, 0, fmt.Errorf("unknown channel %q", channel)
}

type rawReq struct {
	Hex string `json:"hex"` // single byte, e.g. "38"
}

// handleRaw is an escape hatch for sending arbitrary single-byte commands —
// useful for poking at undocumented opcodes during reverse engineering.
func (d *Daemon) handleRaw(w http.ResponseWriter, r *http.Request) {
	var req rawReq
	if err := decode(r, &req); err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	b, err := hex.DecodeString(strings.TrimPrefix(strings.ToLower(req.Hex), "0x"))
	if err != nil || len(b) != 1 {
		writeErr(w, http.StatusBadRequest, "hex must decode to exactly one byte")
		return
	}
	reply, err := d.client.SendCommand(b[0])
	if err != nil {
		writeErr(w, http.StatusBadGateway, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"reply_hex": fmt.Sprintf("%02x", reply)})
}

// silence unused-import warnings if we trim handlers later.
var _ = io.Discard
