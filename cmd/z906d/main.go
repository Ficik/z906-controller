// Command z906d is a daemon that owns a serial connection to a Logitech Z906
// console port and exposes its state and controls over HTTP (TCP for remote
// integrations like Home Assistant, Unix socket for the local CLI).
package main

import (
	"context"
	"flag"
	"fmt"
	"log/slog"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/sfifik/z906-controller/internal/daemon"
	"github.com/sfifik/z906-controller/pkg/z906"
)

func main() {
	device := flag.String("device", envOr("Z906_DEVICE", "/dev/ttyAMA0"), "serial device (Pi GPIO UART; use /dev/ttyUSB0 for a USB adapter)")
	httpAddr := flag.String("http", envOr("Z906_HTTP", ":8086"), "HTTP listen address (empty to disable)")
	socket := flag.String("socket", envOr("Z906_SOCKET", "/run/z906d/z906d.sock"), "Unix socket path (empty to disable)")
	poll := flag.Duration("poll", 2*time.Second, "status poll interval")
	timeout := flag.Duration("timeout", 1*time.Second, "serial read timeout")
	verbose := flag.Bool("v", false, "verbose logging (debug level)")
	trace := flag.Bool("trace", false, "log every serial TX/RX byte (implies -v)")
	enableGPIO := flag.Int("enable-gpio", 0, "BCM GPIO number driving DE-15 pin 15 console-enable (0 = no GPIO control). Pi header pin 7 = BCM 4. Run `gpioinfo gpiochip0` to confirm.")
	defaultEffect := flag.String("default-effect", envOr("Z906_DEFAULT_EFFECT", "3d"), "effect asserted on power-on: 3d, 2.1, 4.1, none")
	mqttBroker := flag.String("mqtt-broker", envOr("Z906_MQTT_BROKER", ""), "MQTT broker URL (e.g. tcp://192.168.1.10:1883). Empty = disabled.")
	mqttUser := flag.String("mqtt-user", envOr("Z906_MQTT_USER", ""), "MQTT username (optional)")
	mqttPass := flag.String("mqtt-pass", envOr("Z906_MQTT_PASS", ""), "MQTT password (optional)")
	mqttTopic := flag.String("mqtt-topic", envOr("Z906_MQTT_TOPIC", "z906"), "MQTT base topic")
	flag.Parse()

	effectByte, err := z906.CommandForEffect(z906.Effect(*defaultEffect))
	if err != nil {
		fmt.Fprintf(os.Stderr, "z906d: invalid --default-effect %q: %v\n", *defaultEffect, err)
		os.Exit(2)
	}

	level := slog.LevelInfo
	if *verbose || *trace {
		level = slog.LevelDebug
	}
	log := slog.New(slog.NewTextHandler(os.Stderr, &slog.HandlerOptions{Level: level}))

	d, dErr := daemon.New(daemon.Config{
		SerialDevice:  *device,
		HTTPAddr:      *httpAddr,
		UnixSocket:    *socket,
		PollInterval:  *poll,
		SerialTimeout: *timeout,
		Trace:         *trace,
		EnableGPIO:    *enableGPIO,
		DefaultEffect: effectByte,
		MQTT: daemon.MQTTConfig{
			Broker:    *mqttBroker,
			Username:  *mqttUser,
			Password:  *mqttPass,
			BaseTopic: *mqttTopic,
		},
		Logger: log,
	})
	if dErr != nil {
		fmt.Fprintln(os.Stderr, "z906d:", dErr)
		os.Exit(1)
	}

	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer cancel()

	if err := d.Run(ctx); err != nil {
		fmt.Fprintln(os.Stderr, "z906d:", err)
		os.Exit(1)
	}
}

func envOr(key, def string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return def
}
