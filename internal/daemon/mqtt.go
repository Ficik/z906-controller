package daemon

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	mqtt "github.com/eclipse/paho.mqtt.golang"
)

// minimal http.ResponseWriter for in-process handler invocation.
type respRec struct {
	code   int
	header http.Header
	body   bytes.Buffer
}

func newResponseRecorder() *respRec        { return &respRec{code: 200, header: http.Header{}} }
func (r *respRec) Header() http.Header     { return r.header }
func (r *respRec) Write(p []byte) (int, error) { return r.body.Write(p) }
func (r *respRec) WriteHeader(s int)        { r.code = s }

// mqttBridge publishes status to an MQTT broker and subscribes to command
// topics. It also publishes Home Assistant MQTT-discovery configs on connect
// so HA materialises switches/selects/number/sensors with no YAML.
type mqttBridge struct {
	cfg    MQTTConfig
	d      *Daemon
	log    *slog.Logger
	cli    mqtt.Client
}

type MQTTConfig struct {
	Broker     string // e.g. tcp://192.168.1.10:1883
	Username   string
	Password   string
	BaseTopic  string // default "z906"
	DeviceName string // default "Logitech Z906"
}

func startMQTT(d *Daemon, cfg MQTTConfig) (*mqttBridge, error) {
	if cfg.BaseTopic == "" {
		cfg.BaseTopic = "z906"
	}
	if cfg.DeviceName == "" {
		cfg.DeviceName = "Logitech Z906"
	}
	cfg.Broker = parseMQTTBroker(cfg.Broker)

	opts := mqtt.NewClientOptions().
		AddBroker(cfg.Broker).
		SetClientID("z906d-" + randSuffix()).
		SetUsername(cfg.Username).
		SetPassword(cfg.Password).
		SetAutoReconnect(true).
		SetCleanSession(true).
		SetConnectTimeout(5 * time.Second).
		SetWill(cfg.BaseTopic+"/availability", "offline", 1, true)

	b := &mqttBridge{cfg: cfg, d: d, log: d.log.With("component", "mqtt")}

	opts.SetOnConnectHandler(func(c mqtt.Client) {
		b.log.Info("connected to broker", "broker", cfg.Broker)
		b.publishAvailability(true)
		b.publishDiscovery()
		b.subscribe(c)
		b.publishState() // give HA an initial value for every entity
	})
	opts.SetConnectionLostHandler(func(_ mqtt.Client, err error) {
		b.log.Warn("broker connection lost", "err", err)
	})

	b.cli = mqtt.NewClient(opts)
	tok := b.cli.Connect()
	if !tok.WaitTimeout(5 * time.Second) {
		return nil, fmt.Errorf("mqtt connect timeout")
	}
	if err := tok.Error(); err != nil {
		return nil, fmt.Errorf("mqtt connect: %w", err)
	}
	return b, nil
}

func (b *mqttBridge) Stop() {
	if b == nil || b.cli == nil {
		return
	}
	b.publishAvailability(false)
	b.cli.Disconnect(250)
}

// --- topics ---------------------------------------------------------------

func (b *mqttBridge) topic(parts ...string) string {
	return b.cfg.BaseTopic + "/" + strings.Join(parts, "/")
}
func (b *mqttBridge) availTopic() string { return b.topic("availability") }
func (b *mqttBridge) stateTopic() string { return b.topic("state") }

func (b *mqttBridge) publishAvailability(online bool) {
	v := "offline"
	if online {
		v = "online"
	}
	b.cli.Publish(b.availTopic(), 1, true, v)
}

// publishState pushes the current statusResp JSON to the broker, retained.
// Every entity references this single topic via its own value_template.
func (b *mqttBridge) publishState() {
	if b == nil || b.cli == nil || !b.cli.IsConnected() {
		return
	}
	st, seen, errStr := b.d.snapshot()
	resp := statusResp{Status: st, LastSeen: seen, Error: errStr}
	if !seen.IsZero() {
		resp.StaleFor = time.Since(seen).Round(time.Millisecond).String()
	}
	if b.d.enable != nil {
		on := b.d.enable.isOn()
		resp.ConsoleEnabled = &on
	}
	raw, _ := json.Marshal(resp)
	b.cli.Publish(b.stateTopic(), 0, true, raw)
}

// --- discovery -----------------------------------------------------------

const haPrefix = "homeassistant"

func (b *mqttBridge) device() map[string]any {
	return map[string]any{
		"identifiers":  []string{"z906_" + b.cfg.BaseTopic},
		"name":         b.cfg.DeviceName,
		"manufacturer": "Logitech",
		"model":        "Z906",
	}
}

func (b *mqttBridge) baseConfig(uniqueID, name string) map[string]any {
	return map[string]any{
		"unique_id":             uniqueID,
		"name":                  name,
		"availability_topic":    b.availTopic(),
		"payload_available":     "online",
		"payload_not_available": "offline",
		"device":                b.device(),
	}
}

func (b *mqttBridge) publishDiscovery() {
	type entity struct {
		component string
		objectID  string
		cfg       map[string]any
	}

	entities := []entity{
		// Power switch — drives /api/power.
		{"switch", "power", merge(b.baseConfig("z906_power", "Power"), map[string]any{
			"state_topic":    b.stateTopic(),
			"value_template": "{% if value_json.console_enabled is defined and value_json.console_enabled == false %}OFF{% elif value_json.status and not value_json.status.standby %}ON{% else %}OFF{% endif %}",
			"state_on":       "ON",
			"state_off":      "OFF",
			"command_topic":  b.topic("cmd", "power"),
			"payload_on":     "on",
			"payload_off":    "off",
		})},

		// Mute (display flag — see README quirks).
		{"switch", "mute", merge(b.baseConfig("z906_mute", "Mute flag"), map[string]any{
			"state_topic":    b.stateTopic(),
			"value_template": "{{ 'ON' if value_json.status and value_json.status.mute_flag else 'OFF' }}",
			"command_topic":  b.topic("cmd", "mute"),
			"payload_on":     "on",
			"payload_off":    "off",
			"icon":           "mdi:volume-mute",
		})},

		// Input selector.
		{"select", "input", merge(b.baseConfig("z906_input", "Input"), map[string]any{
			"state_topic":    b.stateTopic(),
			"value_template": "{{ ['TRS 5.1','RCA 2.0','Optical 1','Optical 2','Coaxial','AUX'][value_json.status.current_input - 1] if value_json.status else None }}",
			"command_topic":  b.topic("cmd", "input"),
			"options":        []string{"TRS 5.1", "RCA 2.0", "Optical 1", "Optical 2", "Coaxial", "AUX"},
			"icon":           "mdi:audio-input-rca",
		})},

		// Effect selector.
		{"select", "effect", merge(b.baseConfig("z906_effect", "Effect"), map[string]any{
			"state_topic":    b.stateTopic(),
			"value_template": "{% set inp = value_json.status.current_input if value_json.status else 0 %}{% set fx = {1:value_json.status.effects.input_1,2:value_json.status.effects.input_2,3:value_json.status.effects.input_3,4:value_json.status.effects.input_4,5:value_json.status.effects.input_5,6:value_json.status.effects.aux} %}{{ fx.get(inp,'none')|upper if fx.get(inp) else 'NONE' }}",
			"command_topic":  b.topic("cmd", "effect"),
			"options":        []string{"3D", "2.1", "4.1", "NONE"},
			"icon":           "mdi:equalizer",
		})},

		// Volume number entities (0..43).
		volumeEntity(b, "main", "Main volume", "mdi:volume-high"),
		volumeEntity(b, "rear", "Rear volume", "mdi:speaker"),
		volumeEntity(b, "center", "Center volume", "mdi:speaker-message"),
		volumeEntity(b, "sub", "Subwoofer volume", "mdi:speaker"),

		// Sensors.
		{"sensor", "temperature", merge(b.baseConfig("z906_temp", "Temperature"), map[string]any{
			"state_topic":    b.topic("sensor", "temp"),
			"unit_of_measurement": "°C",
			"device_class":   "temperature",
			"icon":           "mdi:thermometer",
		})},

		{"binary_sensor", "standby", merge(b.baseConfig("z906_standby", "Standby"), map[string]any{
			"state_topic":    b.stateTopic(),
			"value_template": "{{ 'ON' if value_json.status and value_json.status.standby else 'OFF' }}",
			"icon":           "mdi:power-standby",
		})},
	}

	for _, e := range entities {
		topic := fmt.Sprintf("%s/%s/%s/%s/config", haPrefix, e.component, b.cfg.BaseTopic, e.objectID)
		raw, _ := json.Marshal(e.cfg)
		b.cli.Publish(topic, 1, true, raw)
	}
}

func volumeEntity(b *mqttBridge, channel, name, icon string) struct {
	component string
	objectID  string
	cfg       map[string]any
} {
	return struct {
		component string
		objectID  string
		cfg       map[string]any
	}{
		component: "number",
		objectID:  "volume_" + channel,
		cfg: merge(b.baseConfig("z906_volume_"+channel, name), map[string]any{
			"state_topic":         b.stateTopic(),
			"value_template":      fmt.Sprintf("{{ value_json.status.%s_level if value_json.status else 0 }}", levelField(channel)),
			"command_topic":       b.topic("cmd", "volume", channel),
			"min":                 0,
			"max":                 43,
			"step":                1,
			"mode":                "slider",
			"icon":                icon,
		}),
	}
}

func levelField(channel string) string {
	switch channel {
	case "main":
		return "main"
	case "rear":
		return "rear"
	case "center":
		return "center"
	case "sub":
		return "sub"
	}
	return channel
}

// --- subscriptions / commands -------------------------------------------

func (b *mqttBridge) subscribe(c mqtt.Client) {
	c.Subscribe(b.topic("cmd", "power"), 1, b.handleCmd)
	c.Subscribe(b.topic("cmd", "mute"), 1, b.handleCmd)
	c.Subscribe(b.topic("cmd", "input"), 1, b.handleCmd)
	c.Subscribe(b.topic("cmd", "effect"), 1, b.handleCmd)
	c.Subscribe(b.topic("cmd", "volume", "+"), 1, b.handleCmd)
}

func (b *mqttBridge) handleCmd(_ mqtt.Client, m mqtt.Message) {
	topic := m.Topic()
	payload := strings.TrimSpace(string(m.Payload()))
	b.log.Debug("mqtt cmd", "topic", topic, "payload", payload)

	parts := strings.Split(topic, "/")
	if len(parts) < 3 {
		return
	}
	switch parts[2] {
	case "power":
		b.callPower(strings.EqualFold(payload, "on") || payload == "ON")
	case "mute":
		b.callMute(strings.EqualFold(payload, "on") || payload == "ON")
	case "input":
		b.callInput(payload)
	case "effect":
		b.callEffect(payload)
	case "volume":
		if len(parts) >= 4 {
			b.callVolume(parts[3], payload)
		}
	}
	// Refresh state immediately after every command so HA UI feels snappy.
	b.publishState()
	b.publishTemp()
}

func (b *mqttBridge) callPower(on bool) {
	body := map[string]bool{"on": on}
	b.callHandler("POST", "/api/power", body)
}
func (b *mqttBridge) callMute(on bool) {
	b.callHandler("POST", "/api/mute", map[string]bool{"on": on})
}
func (b *mqttBridge) callInput(name string) {
	// Accept either internal slugs or the human strings we publish.
	slug := strings.ToLower(name)
	switch slug {
	case "trs 5.1", "trs":
		slug = "1"
	case "rca 2.0", "rca":
		slug = "2"
	case "optical 1":
		slug = "3"
	case "optical 2":
		slug = "4"
	case "coaxial":
		slug = "5"
	case "aux", "trs 2.0":
		slug = "aux"
	}
	b.callHandler("POST", "/api/input", map[string]string{"input": slug})
}
func (b *mqttBridge) callEffect(name string) {
	v := strings.ToLower(name)
	switch v {
	case "none":
		v = "none"
	case "3d":
		v = "3d"
	case "2.1", "4.1":
		// already correct
	}
	b.callHandler("POST", "/api/effect", map[string]string{"effect": v})
}
func (b *mqttBridge) callVolume(channel, payload string) {
	if strings.HasPrefix(payload, "+") || strings.HasPrefix(payload, "-") {
		n, err := strconv.Atoi(payload)
		if err != nil {
			return
		}
		b.callHandler("POST", "/api/volume", map[string]any{"channel": channel, "delta": n})
		return
	}
	n, err := strconv.Atoi(payload)
	if err != nil {
		// HA sometimes sends floats like "25.0".
		f, err2 := strconv.ParseFloat(payload, 64)
		if err2 != nil {
			return
		}
		n = int(f + 0.5)
	}
	b.callHandler("POST", "/api/volume", map[string]any{"channel": channel, "level": n})
}

// callHandler invokes the daemon directly (no HTTP round-trip) by calling
// the same business-logic helpers the handlers use. Cheaper and avoids
// having to run a fake HTTP request.
func (b *mqttBridge) callHandler(method, path string, body any) {
	// Round-trip via the in-process http handler so MQTT and REST share
	// behaviour exactly. We don't care about the response — we'll re-publish
	// state right after.
	raw, _ := json.Marshal(body)
	req, _ := http.NewRequest(method, path, strings.NewReader(string(raw)))
	req.Header.Set("Content-Type", "application/json")
	rr := newResponseRecorder()
	b.d.routes().ServeHTTP(rr, req)
	if rr.code >= 400 {
		b.log.Warn("mqtt-driven handler returned error", "path", path, "status", rr.code, "body", rr.body.String())
	}
}

// --- temperature, periodic publishing ------------------------------------

func (b *mqttBridge) publishTemp() {
	if b == nil || b.cli == nil || !b.cli.IsConnected() {
		return
	}
	if b.d.enable != nil && !b.d.enable.isOn() {
		return // amp off, nothing to read
	}
	v, err := b.d.client.MainTemp()
	if err != nil {
		return
	}
	b.cli.Publish(b.topic("sensor", "temp"), 0, true, fmt.Sprintf("%d", v))
}

// publishLoop drives periodic state + temperature publishes on top of the
// daemon's regular poll. Most state goes out via the post-refresh hook below;
// this just adds the slower temperature sensor.
func (b *mqttBridge) publishLoop(ctx context.Context) {
	t := time.NewTicker(15 * time.Second)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			b.publishTemp()
		}
	}
}

// --- helpers --------------------------------------------------------------

func merge(a, b map[string]any) map[string]any {
	out := make(map[string]any, len(a)+len(b))
	for k, v := range a {
		out[k] = v
	}
	for k, v := range b {
		out[k] = v
	}
	return out
}

func randSuffix() string {
	return strconv.FormatInt(time.Now().UnixNano()&0xFFFFFF, 16)
}

// parseMQTTBroker accepts either a bare host[:port] or a tcp://host:port URL
// and returns the canonical form Paho wants.
func parseMQTTBroker(s string) string {
	if strings.Contains(s, "://") {
		return s
	}
	u := url.URL{Scheme: "tcp", Host: s}
	if !strings.Contains(s, ":") {
		u.Host = s + ":1883"
	}
	return u.String()
}
