package z906

import (
	"fmt"
	"io"
	"sync"
	"time"

	"go.bug.st/serial"
)

// Port is the subset of serial.Port we use; broken out so tests can supply
// fakes.
type Port interface {
	io.ReadWriteCloser
	SetReadTimeout(t time.Duration) error
}

// Client owns a serial port to the Z906 console connector and serializes all
// access. All public methods are safe for concurrent use.
type Client struct {
	port    Port
	timeout time.Duration

	mu sync.Mutex
}

// Open opens the named serial device with the Z906's wire settings (57600,
// 8-bit, odd parity, 1 stop bit).
func Open(device string, timeout time.Duration) (*Client, error) {
	if timeout <= 0 {
		timeout = DefaultTimeout
	}
	mode := &serial.Mode{
		BaudRate: BaudRate,
		DataBits: 8,
		Parity:   serial.OddParity,
		StopBits: serial.OneStopBit,
	}
	p, err := serial.Open(device, mode)
	if err != nil {
		return nil, fmt.Errorf("open %s: %w", device, err)
	}
	if err := p.SetReadTimeout(timeout); err != nil {
		_ = p.Close()
		return nil, fmt.Errorf("set read timeout: %w", err)
	}
	return &Client{port: p, timeout: timeout}, nil
}

// NewWithPort wraps an already-opened port (useful for tests).
func NewWithPort(p Port, timeout time.Duration) *Client {
	if timeout <= 0 {
		timeout = DefaultTimeout
	}
	_ = p.SetReadTimeout(timeout)
	return &Client{port: p, timeout: timeout}
}

func (c *Client) Close() error {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.port.Close()
}

// readN reads exactly n bytes or returns an error if the read times out
// before they arrive. SetReadTimeout governs the per-call deadline.
func (c *Client) readN(n int) ([]byte, error) {
	buf := make([]byte, n)
	deadline := time.Now().Add(c.timeout + 500*time.Millisecond)
	got := 0
	for got < n {
		if time.Now().After(deadline) {
			return nil, fmt.Errorf("serial read: timeout after %d/%d bytes", got, n)
		}
		nn, err := c.port.Read(buf[got:])
		if err != nil {
			return nil, fmt.Errorf("serial read: %w", err)
		}
		if nn == 0 {
			// SetReadTimeout caused a short read; treat as timeout retry.
			continue
		}
		got += nn
	}
	return buf, nil
}

// drain discards any bytes already sitting in the read buffer. We do this
// before issuing a request so stale unsolicited bytes can't be mistaken for
// the reply.
func (c *Client) drain() {
	buf := make([]byte, 64)
	prev := c.timeout
	_ = c.port.SetReadTimeout(10 * time.Millisecond)
	for {
		n, err := c.port.Read(buf)
		if err != nil || n == 0 {
			break
		}
	}
	_ = c.port.SetReadTimeout(prev)
}

// fetchStatusFrame issues GET_STATUS and returns the raw wire frame. The
// status frame's third byte (index 2) carries the payload length, so we read
// the 3-byte header first, then read payload + 1 (LRC) more bytes. Callers
// hold c.mu.
func (c *Client) fetchStatusFrame() ([]byte, error) {
	c.drain()
	if _, err := c.port.Write([]byte{GetStatus}); err != nil {
		return nil, fmt.Errorf("write GET_STATUS: %w", err)
	}
	header, err := c.readN(StatusHeaderLen)
	if err != nil {
		return nil, err
	}
	if header[StatusSTX] != ExpSTX {
		return nil, fmt.Errorf("status frame: bad STX 0x%02X", header[StatusSTX])
	}
	if header[StatusModel] != ExpModelStatus {
		return nil, fmt.Errorf("status frame: bad model 0x%02X", header[StatusModel])
	}
	payloadLen := int(header[StatusLength])
	totalLen := payloadLen + 4
	if totalLen > StatusFrameMaxLen {
		return nil, fmt.Errorf("status frame: payload length %d exceeds cap %d", payloadLen, StatusFrameMaxLen-4)
	}
	rest, err := c.readN(payloadLen + 1) // payload + LRC
	if err != nil {
		return nil, err
	}
	frame := make([]byte, 0, totalLen)
	frame = append(frame, header...)
	frame = append(frame, rest...)
	return frame, nil
}

// FetchStatus issues GET_STATUS and returns the parsed status frame.
func (c *Client) FetchStatus() (Status, []byte, error) {
	c.mu.Lock()
	defer c.mu.Unlock()

	frame, err := c.fetchStatusFrame()
	if err != nil {
		return Status{}, frame, err
	}
	if got, want := frame[len(frame)-1], LRC(frame); got != want {
		return Status{}, frame, fmt.Errorf("status frame: bad LRC 0x%02X (want 0x%02X)", got, want)
	}
	st, err := ParseStatus(frame)
	return st, frame, err
}

// SendCommand issues a single-byte command and returns the single-byte ack.
// Used for actions like MUTE_ON, SELECT_INPUT_*, level deltas, effects.
func (c *Client) SendCommand(cmd byte) (byte, error) {
	c.mu.Lock()
	defer c.mu.Unlock()

	c.drain()
	if _, err := c.port.Write([]byte{cmd}); err != nil {
		return 0, fmt.Errorf("write cmd 0x%02X: %w", cmd, err)
	}
	reply, err := c.readN(1)
	if err != nil {
		return 0, err
	}
	return reply[0], nil
}

// SetStatusByte performs a "double-byte" command: read the current status
// frame, mutate one field, recompute the LRC, write it back, and consume the
// 5-byte ACK. This is how main/rear/center/sub levels are written absolutely.
//
// idx must be one of StatusMainLevel / StatusReadLevel / StatusCenterLevel /
// StatusSubLevel.
func (c *Client) SetStatusByte(idx int, value byte) error {
	if idx < StatusMainLevel || idx > StatusSubLevel {
		return fmt.Errorf("SetStatusByte: index 0x%02X not writable", idx)
	}
	c.mu.Lock()
	defer c.mu.Unlock()

	frame, err := c.fetchStatusFrame()
	if err != nil {
		return fmt.Errorf("read status before write: %w", err)
	}
	if idx >= len(frame)-1 {
		return fmt.Errorf("SetStatusByte: index 0x%02X out of frame (len %d)", idx, len(frame))
	}
	frame[idx] = value
	frame[len(frame)-1] = LRC(frame)
	if _, err := c.port.Write(frame); err != nil {
		return fmt.Errorf("write status: %w", err)
	}
	if _, err := c.readN(AckFrameLen); err != nil {
		return fmt.Errorf("read ACK: %w", err)
	}
	return nil
}

// PowerOn issues the multi-byte power-on sequence from protocol.rst:
//   11 11 / <effect> / 39 38 30 39
// The single-byte 0x11 used by the original Arduino libraries doesn't reliably
// wake all firmware variants. effect is the byte for the desired DSP effect
// (e.g. SelectEffectNo) — defaults to no-effect if 0.
func (c *Client) PowerOn(effect byte) error {
	if effect == 0 {
		effect = SelectEffectNo
	}
	c.mu.Lock()
	defer c.mu.Unlock()

	c.drain()
	seq := []byte{0x11, 0x11, effect, 0x39, 0x38, 0x30, 0x39}
	if _, err := c.port.Write(seq); err != nil {
		return fmt.Errorf("write power-on: %w", err)
	}
	// The amp echoes most bytes back; drain whatever it sends so the next
	// command starts clean. Echoes can be noisy on cold boot.
	time.Sleep(200 * time.Millisecond)
	c.drain()
	return nil
}

// SaveSettings tells the amp to write current state to its EEPROM (0x36).
// EEPROM has a finite write-cycle budget; don't call this on a tight loop.
// Used on graceful daemon shutdown so volumes/effects survive a restart.
func (c *Client) SaveSettings() error {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.drain()
	if _, err := c.port.Write([]byte{EepromSave}); err != nil {
		return fmt.Errorf("write EEPROM_SAVE: %w", err)
	}
	time.Sleep(100 * time.Millisecond)
	c.drain()
	return nil
}

// PowerOff issues the power-off sequence: 30 37 36 (reset idle + unknown +
// EEPROM save). This DOES write EEPROM, so don't call it on a tight loop.
func (c *Client) PowerOff() error {
	c.mu.Lock()
	defer c.mu.Unlock()

	c.drain()
	if _, err := c.port.Write([]byte{0x30, 0x37, 0x36}); err != nil {
		return fmt.Errorf("write power-off: %w", err)
	}
	time.Sleep(200 * time.Millisecond)
	c.drain()
	return nil
}

// MainTemp issues GET_TEMP and returns the value of the main temperature
// sensor. The returned unit is whatever the DSP reports (no calibration
// information is documented).
func (c *Client) MainTemp() (uint8, error) {
	c.mu.Lock()
	defer c.mu.Unlock()

	c.drain()
	if _, err := c.port.Write([]byte{GetTemp}); err != nil {
		return 0, fmt.Errorf("write GET_TEMP: %w", err)
	}
	frame, err := c.readN(TempFrameLen)
	if err != nil {
		return 0, err
	}
	// GET_TEMP echoes the request byte before the AA-frame:
	//   25 AA 0C 05 00 t1 t2 t3 00 LRC
	// The third byte (frame[3] = 0x05) is the payload length; main sensor is t3.
	if frame[0] != GetTemp {
		return 0, fmt.Errorf("temp frame: missing echo 0x%02X", frame[0])
	}
	if frame[1] != ExpSTX || frame[2] != ExpModelTemp {
		return 0, fmt.Errorf("temp frame: bad header 0x%02X 0x%02X", frame[1], frame[2])
	}
	return frame[7], nil
}
