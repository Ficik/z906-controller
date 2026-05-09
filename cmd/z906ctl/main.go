// Command z906ctl is a thin client for z906d. It speaks HTTP to the daemon
// over a Unix socket so it can be safely allowed for non-root users without
// exposing the TCP API to the world.
package main

import (
	"bytes"
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"strconv"
	"strings"
	"time"
)

const usage = `z906ctl — control the Logitech Z906 via the local daemon

Usage: z906ctl [--socket PATH] [--json] <command> [args]

With --json, the raw daemon response is printed unchanged (useful for jq).

Commands:
  status [--raw]             show cached status (--raw prints the wire frame)
  refresh                    force a status refresh, then show it
  temp                       read main temperature sensor
  power on|off               PWM amplifier on/off
  mute  on|off               mute on/off
  input <name>               select input (1..5, aux, rca, optical-1, ...)
  effect <name>              set effect on current input (3d, 2.1, 4.1, none)
  volume <ch> <value>        ch = main|rear|center|sub
                             value = 0..255 (absolute) or +N / -N (delta)
  raw <hex>                  send a raw single-byte command (debugging)

Environment:
  Z906_SOCKET   default unix socket path
`

type client struct {
	http     *http.Client
	jsonMode bool
}

func newClient(socket string) *client {
	return &client{
		http: &http.Client{
			Timeout: 5 * time.Second,
			Transport: &http.Transport{
				DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
					var d net.Dialer
					return d.DialContext(ctx, "unix", socket)
				},
			},
		},
	}
}

func (c *client) do(method, path string, body any, out any) error {
	var rdr io.Reader
	if body != nil {
		buf, err := json.Marshal(body)
		if err != nil {
			return err
		}
		rdr = bytes.NewReader(buf)
	}
	req, err := http.NewRequest(method, "http://unix"+path, rdr)
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := c.http.Do(req)
	if err != nil {
		return fmt.Errorf("daemon unreachable: %w", err)
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(resp.Body)
	if resp.StatusCode >= 400 {
		var ae struct{ Error string `json:"error"` }
		_ = json.Unmarshal(raw, &ae)
		if ae.Error != "" {
			return fmt.Errorf("%s: %s", resp.Status, ae.Error)
		}
		return fmt.Errorf("%s: %s", resp.Status, strings.TrimSpace(string(raw)))
	}
	if c.jsonMode {
		// Pretty-print and bypass any caller-provided typed unmarshal.
		var v any
		if err := json.Unmarshal(raw, &v); err == nil {
			pretty, _ := json.MarshalIndent(v, "", "  ")
			fmt.Println(string(pretty))
		} else {
			os.Stdout.Write(raw)
		}
		return errSilent
	}
	if out != nil {
		return json.Unmarshal(raw, out)
	}
	return nil
}

// errSilent signals "request was successful and already printed; the caller
// should not produce more output". dispatch checks for this explicitly.
var errSilent = fmt.Errorf("z906ctl: silent success")

func main() {
	socket := flag.String("socket", envOr("Z906_SOCKET", "/run/z906d/z906d.sock"), "daemon Unix socket path")
	jsonOut := flag.Bool("json", false, "print the raw daemon JSON response (for jq, scripts, etc.)")
	flag.Usage = func() { fmt.Fprint(os.Stderr, usage) }
	flag.Parse()

	if flag.NArg() == 0 {
		flag.Usage()
		os.Exit(2)
	}
	c := newClient(*socket)
	c.jsonMode = *jsonOut
	cmd := flag.Arg(0)
	args := flag.Args()[1:]

	if err := dispatch(c, cmd, args); err != nil && err != errSilent {
		fmt.Fprintln(os.Stderr, "z906ctl:", err)
		os.Exit(1)
	}
}

func dispatch(c *client, cmd string, args []string) error {
	switch cmd {
	case "status":
		return printStatus(c, "GET", "/api/status", nil, args)
	case "refresh":
		return printStatus(c, "POST", "/api/refresh", nil, args)
	case "temp":
		var resp map[string]any
		if err := c.do("GET", "/api/temp", nil, &resp); err != nil {
			return err
		}
		fmt.Println(resp["temp"])
		return nil
	case "power":
		on, err := parseOnOff(args)
		if err != nil {
			return err
		}
		return printStatus(c, "POST", "/api/power", map[string]bool{"on": on}, nil)
	case "mute":
		on, err := parseOnOff(args)
		if err != nil {
			return err
		}
		return printStatus(c, "POST", "/api/mute", map[string]bool{"on": on}, nil)
	case "input":
		if len(args) != 1 {
			return fmt.Errorf("input takes exactly one argument")
		}
		return printStatus(c, "POST", "/api/input", map[string]string{"input": args[0]}, nil)
	case "effect":
		if len(args) != 1 {
			return fmt.Errorf("effect takes exactly one argument")
		}
		return printStatus(c, "POST", "/api/effect", map[string]string{"effect": args[0]}, nil)
	case "volume":
		if len(args) != 2 {
			return fmt.Errorf("volume takes <channel> <value>")
		}
		body, err := parseVolume(args[0], args[1])
		if err != nil {
			return err
		}
		return printStatus(c, "POST", "/api/volume", body, nil)
	case "raw":
		if len(args) != 1 {
			return fmt.Errorf("raw takes one hex byte")
		}
		var resp map[string]string
		if err := c.do("POST", "/api/raw", map[string]string{"hex": args[0]}, &resp); err != nil {
			return err
		}
		fmt.Printf("reply: 0x%s\n", resp["reply_hex"])
		return nil
	case "-h", "--help", "help":
		fmt.Print(usage)
		return nil
	}
	return fmt.Errorf("unknown command %q (try z906ctl help)", cmd)
}

func parseOnOff(args []string) (bool, error) {
	if len(args) != 1 {
		return false, fmt.Errorf("expected on|off")
	}
	switch strings.ToLower(args[0]) {
	case "on", "true", "1":
		return true, nil
	case "off", "false", "0":
		return false, nil
	}
	return false, fmt.Errorf("expected on|off, got %q", args[0])
}

func parseVolume(channel, value string) (map[string]any, error) {
	body := map[string]any{"channel": channel}
	if strings.HasPrefix(value, "+") || strings.HasPrefix(value, "-") {
		n, err := strconv.Atoi(value)
		if err != nil {
			return nil, fmt.Errorf("delta %q: %w", value, err)
		}
		body["delta"] = n
		return body, nil
	}
	n, err := strconv.Atoi(value)
	if err != nil {
		return nil, fmt.Errorf("level %q: %w", value, err)
	}
	body["level"] = n
	return body, nil
}

func printStatus(c *client, method, path string, body any, args []string) error {
	raw := false
	for _, a := range args {
		if a == "--raw" {
			raw = true
		}
	}
	var resp struct {
		Status *struct {
			MainLevel    int   `json:"main_level"`
			RearLevel    int   `json:"rear_level"`
			CenterLevel  int   `json:"center_level"`
			SubLevel     int   `json:"sub_level"`
			CurrentInput int   `json:"current_input"`
			MuteFlag     bool  `json:"mute_flag"`
			Standby      bool  `json:"standby"`
			AutoStandby  bool  `json:"auto_standby"`
			SignalStatus int   `json:"signal_status"`
			RawFrame     string `json:"raw_frame"`
			Effects      struct {
				Input1, Input2, Input3, Input4, Input5, Aux string
			} `json:"effects"`
		} `json:"status"`
		LastSeen time.Time `json:"last_seen"`
		StaleFor string    `json:"stale_for"`
		Error    string    `json:"last_error"`
	}
	if err := c.do(method, path, body, &resp); err != nil {
		return err
	}
	if resp.Status == nil {
		fmt.Println("(no status cached yet)")
		if resp.Error != "" {
			fmt.Println("last error:", resp.Error)
		}
		return nil
	}
	s := resp.Status
	fmt.Printf("input:    %d\n", s.CurrentInput)
	fmt.Printf("levels:   main=%d rear=%d center=%d sub=%d\n",
		s.MainLevel, s.RearLevel, s.CenterLevel, s.SubLevel)
	standby := "on"
	if !s.Standby {
		standby = "off"
	}
	fmt.Printf("power:    standby=%s auto-standby=%v mute-flag=%v\n", standby, s.AutoStandby, s.MuteFlag)
	fmt.Printf("signal:   0x%02X\n", s.SignalStatus)
	fmt.Printf("effects:  in1=%s in2=%s in3=%s in4=%s in5=%s aux=%s\n",
		s.Effects.Input1, s.Effects.Input2, s.Effects.Input3,
		s.Effects.Input4, s.Effects.Input5, s.Effects.Aux)
	if resp.StaleFor != "" {
		fmt.Printf("seen:     %s ago\n", resp.StaleFor)
	}
	if resp.Error != "" {
		fmt.Printf("warn:     %s\n", resp.Error)
	}
	if raw {
		fmt.Printf("raw:      %s\n", s.RawFrame)
	}
	return nil
}

func envOr(key, def string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return def
}
