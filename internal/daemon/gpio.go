package daemon

import (
	"fmt"

	"github.com/warthog618/go-gpiocdev"
)

// enableLine wraps the GPIO line driving the Z906's console-enable pin
// (DE-15 pin 15). Active-low: low = "console connected" = amp powered up.
type enableLine struct {
	line *gpiocdev.Line
	on   bool
}

// openEnableLine claims the given GPIO line on the default chip and drives it
// low (amp on). chip defaults to gpiochip0, which is the only chip on a Pi 2B.
func openEnableLine(offset int) (*enableLine, error) {
	l, err := gpiocdev.RequestLine("gpiochip0", offset,
		gpiocdev.AsOutput(0), // 0 = console connected at startup
		gpiocdev.WithConsumer("z906d"))
	if err != nil {
		return nil, fmt.Errorf("claim gpio %d: %w", offset, err)
	}
	return &enableLine{line: l, on: true}, nil
}

func (e *enableLine) set(on bool) error {
	if e == nil {
		return nil
	}
	v := 1 // line high = console disconnected = amp off
	if on {
		v = 0
	}
	if err := e.line.SetValue(v); err != nil {
		return err
	}
	e.on = on
	return nil
}

func (e *enableLine) isOn() bool {
	if e == nil {
		return false
	}
	return e.on
}

func (e *enableLine) Close() error {
	if e == nil || e.line == nil {
		return nil
	}
	// Park the line high (amp off) on shutdown so we don't leave it powered.
	_ = e.line.SetValue(1)
	return e.line.Close()
}
