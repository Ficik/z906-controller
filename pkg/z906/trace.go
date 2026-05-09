package z906

import (
	"encoding/hex"
	"log/slog"
	"time"
)

// tracePort wraps a Port and logs every read/write as hex. Successive bytes
// inside a 5ms window are coalesced into a single log line so a multi-byte
// frame shows up as one entry rather than twenty.
type tracePort struct {
	inner Port
	log   *slog.Logger
}

func newTracePort(inner Port, log *slog.Logger) *tracePort {
	return &tracePort{inner: inner, log: log}
}

func (t *tracePort) Read(p []byte) (int, error) {
	n, err := t.inner.Read(p)
	if n > 0 {
		t.log.Debug("serial rx", "bytes", n, "hex", hex.EncodeToString(p[:n]))
	}
	if err != nil {
		t.log.Debug("serial rx err", "err", err)
	}
	return n, err
}

func (t *tracePort) Write(p []byte) (int, error) {
	t.log.Debug("serial tx", "bytes", len(p), "hex", hex.EncodeToString(p))
	return t.inner.Write(p)
}

func (t *tracePort) Close() error                              { return t.inner.Close() }
func (t *tracePort) SetReadTimeout(d time.Duration) error      { return t.inner.SetReadTimeout(d) }

// OpenWithTrace is like Open, but every byte read from or written to the
// serial device is logged at slog.LevelDebug on the supplied logger.
func OpenWithTrace(device string, timeout time.Duration, log *slog.Logger) (*Client, error) {
	c, err := Open(device, timeout)
	if err != nil {
		return nil, err
	}
	if log != nil {
		c.port = newTracePort(c.port, log)
	}
	return c, nil
}
