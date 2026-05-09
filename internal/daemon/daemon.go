// Package daemon hosts the Z906 service: it owns the serial client, keeps a
// cached copy of the last-known status, and serves an HTTP API on both a TCP
// listener (for Home Assistant et al.) and a Unix socket (for the local CLI).
package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"sync"
	"time"

	"github.com/sfifik/z906-controller/pkg/z906"
)

type Config struct {
	SerialDevice  string
	HTTPAddr      string        // e.g. ":8086"; empty disables TCP
	UnixSocket    string        // e.g. "/run/z906d/z906d.sock"; empty disables IPC
	PollInterval  time.Duration // 0 → 2s
	SerialTimeout time.Duration
	Trace         bool   // log every TX/RX byte at debug level
	EnableGPIO    int    // GPIO line driving DE-15 pin 15; 0 = disabled
	DefaultEffect byte   // effect byte to use in the wake-up sequence; 0 → 3D
	MQTT          MQTTConfig
	Logger        *slog.Logger
}

type Daemon struct {
	cfg    Config
	client *z906.Client
	enable *enableLine
	mqtt   *mqttBridge
	log    *slog.Logger

	mu        sync.RWMutex
	status    *z906.Status
	lastTemp  *uint8
	lastError string
	lastSeen  time.Time
}

func New(cfg Config) (*Daemon, error) {
	if cfg.PollInterval <= 0 {
		cfg.PollInterval = 2 * time.Second
	}
	if cfg.SerialTimeout <= 0 {
		cfg.SerialTimeout = z906.DefaultTimeout
	}
	if cfg.Logger == nil {
		cfg.Logger = slog.Default()
	}
	var (
		cli *z906.Client
		err error
	)
	if cfg.Trace {
		cli, err = z906.OpenWithTrace(cfg.SerialDevice, cfg.SerialTimeout, cfg.Logger)
	} else {
		cli, err = z906.Open(cfg.SerialDevice, cfg.SerialTimeout)
	}
	if err != nil {
		return nil, err
	}
	d := &Daemon{cfg: cfg, client: cli, log: cfg.Logger}
	if cfg.EnableGPIO > 0 {
		ln, err := openEnableLine(cfg.EnableGPIO)
		if err != nil {
			_ = cli.Close()
			return nil, err
		}
		d.enable = ln
		cfg.Logger.Info("enable line claimed", "gpio", cfg.EnableGPIO)
	}
	if d.cfg.DefaultEffect == 0 {
		d.cfg.DefaultEffect = z906.SelectEffect3D
	}
	return d, nil
}

// Run starts the poll loop and HTTP listeners and blocks until ctx is done.
func (d *Daemon) Run(ctx context.Context) error {
	defer d.client.Close()
	defer d.enable.Close()

	if d.cfg.MQTT.Broker != "" {
		mb, err := startMQTT(d, d.cfg.MQTT)
		if err != nil {
			d.log.Warn("mqtt disabled", "err", err)
		} else {
			d.mqtt = mb
			defer d.mqtt.Stop()
			go d.mqtt.publishLoop(ctx)
		}
	}

	mux := d.routes()
	srv := &http.Server{Handler: mux}

	var wg sync.WaitGroup
	listeners, err := d.startListeners(srv, &wg)
	if err != nil {
		return err
	}

	wg.Add(1)
	go func() {
		defer wg.Done()
		d.pollLoop(ctx)
	}()

	<-ctx.Done()
	d.log.Info("shutting down")

	// Ask the amp to flush its EEPROM so the next boot starts from the
	// right levels/effects regardless of whether the user clicked "off" or
	// just stopped the daemon.
	if d.enable == nil || d.enable.isOn() {
		if err := d.client.SaveSettings(); err != nil {
			d.log.Warn("EEPROM save on shutdown failed", "err", err)
		} else {
			d.log.Debug("amp EEPROM saved")
		}
	}

	shutdownCtx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	_ = srv.Shutdown(shutdownCtx)
	for _, ln := range listeners {
		_ = ln.Close()
	}
	if d.cfg.UnixSocket != "" {
		_ = os.Remove(d.cfg.UnixSocket)
	}
	wg.Wait()
	return nil
}

func (d *Daemon) startListeners(srv *http.Server, wg *sync.WaitGroup) ([]net.Listener, error) {
	var listeners []net.Listener

	if d.cfg.HTTPAddr != "" {
		ln, err := net.Listen("tcp", d.cfg.HTTPAddr)
		if err != nil {
			return nil, fmt.Errorf("listen tcp %s: %w", d.cfg.HTTPAddr, err)
		}
		d.log.Info("http listening", "addr", ln.Addr().String())
		listeners = append(listeners, ln)
		wg.Add(1)
		go func() {
			defer wg.Done()
			if err := srv.Serve(ln); err != nil && !errors.Is(err, http.ErrServerClosed) {
				d.log.Error("http serve", "err", err)
			}
		}()
	}

	if d.cfg.UnixSocket != "" {
		if err := os.MkdirAll(filepath.Dir(d.cfg.UnixSocket), 0o755); err != nil {
			return nil, fmt.Errorf("mkdir socket dir: %w", err)
		}
		_ = os.Remove(d.cfg.UnixSocket)
		ln, err := net.Listen("unix", d.cfg.UnixSocket)
		if err != nil {
			return nil, fmt.Errorf("listen unix %s: %w", d.cfg.UnixSocket, err)
		}
		// World-writable by default so a non-root user can use the CLI;
		// tighten via systemd unit if you want stricter access.
		_ = os.Chmod(d.cfg.UnixSocket, 0o666)
		d.log.Info("unix socket listening", "path", d.cfg.UnixSocket)
		listeners = append(listeners, ln)
		wg.Add(1)
		go func() {
			defer wg.Done()
			if err := srv.Serve(ln); err != nil && !errors.Is(err, http.ErrServerClosed) {
				d.log.Error("unix serve", "err", err)
			}
		}()
	}

	if len(listeners) == 0 {
		return nil, errors.New("no listeners configured (set http addr or unix socket)")
	}
	return listeners, nil
}

func (d *Daemon) pollLoop(ctx context.Context) {
	t := time.NewTicker(d.cfg.PollInterval)
	defer t.Stop()
	d.refresh()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			d.refresh()
		}
	}
}

// waitForAmp sends the multi-byte power-on sequence and polls GET_STATUS
// until the amp replies, or until ctx/the budget elapses. The amp typically
// needs ~1–3 seconds to come up after console-enable goes low; sending the
// wake sequence too early is silently dropped, so we retry.
func (d *Daemon) waitForAmp(ctx context.Context) {
	const (
		initialSettle = 500 * time.Millisecond
		retryEvery    = 600 * time.Millisecond
		budget        = 8 * time.Second
	)

	select {
	case <-ctx.Done():
		return
	case <-time.After(initialSettle):
	}

	wakeEffect := d.cfg.DefaultEffect
	deadline := time.Now().Add(budget)
	for {
		_ = d.client.PowerOn(wakeEffect) // idempotent; ignore write-only errors
		if _, _, err := d.client.FetchStatus(); err == nil {
			d.log.Debug("amp is up", "effect", fmt.Sprintf("0x%02X", wakeEffect))
			// Belt-and-braces: re-assert the effect for the current input
			// after the amp settles, in case the wake-sequence's XX byte
			// landed before the amp had restored EEPROM state.
			time.Sleep(150 * time.Millisecond)
			_, _ = d.client.SendCommand(wakeEffect)
			return
		}
		if time.Now().After(deadline) {
			d.log.Warn("amp did not respond after power-on; check wiring or amp state")
			return
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(retryEvery):
		}
	}
}

func (d *Daemon) refresh() {
	// If we control the console-enable line and it's off, the amp won't reply
	// — don't waste cycles or pollute the log with timeouts.
	if d.enable != nil && !d.enable.isOn() {
		d.mu.Lock()
		d.status = nil
		d.lastError = ""
		d.mu.Unlock()
		return
	}
	st, _, err := d.client.FetchStatus()
	d.mu.Lock()
	defer d.mu.Unlock()
	if err != nil {
		d.lastError = err.Error()
		d.log.Debug("status refresh failed", "err", err)
		return
	}
	d.lastError = ""
	d.lastSeen = time.Now()
	d.status = &st
	if d.mqtt != nil {
		go d.mqtt.publishState()
	}
}

// snapshot returns the cached status (may be nil if never fetched
// successfully) along with metadata about freshness.
func (d *Daemon) snapshot() (status *z906.Status, lastSeen time.Time, lastErr string) {
	d.mu.RLock()
	defer d.mu.RUnlock()
	return d.status, d.lastSeen, d.lastError
}

// --- HTTP plumbing ---------------------------------------------------------

type apiError struct {
	Error string `json:"error"`
}

func writeJSON(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(v)
}

func writeErr(w http.ResponseWriter, code int, msg string) {
	writeJSON(w, code, apiError{Error: msg})
}

func (d *Daemon) routes() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /api/status", d.handleStatus)
	mux.HandleFunc("POST /api/refresh", d.handleRefresh)
	mux.HandleFunc("GET /api/temp", d.handleTemp)
	mux.HandleFunc("POST /api/power", d.handlePower)
	mux.HandleFunc("POST /api/mute", d.handleMute)
	mux.HandleFunc("POST /api/input", d.handleInput)
	mux.HandleFunc("POST /api/effect", d.handleEffect)
	mux.HandleFunc("POST /api/volume", d.handleVolume)
	mux.HandleFunc("POST /api/raw", d.handleRaw)
	mux.Handle("GET /", webHandler())
	return mux
}
