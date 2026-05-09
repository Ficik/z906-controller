// Package z906 implements the Logitech Z906 console serial protocol.
//
// The Z906 main board exposes a TTL-serial interface (3.3V, 57600 8O1) on the
// DE-15 console connector. Pin 15 must be tied to GND for the unit to accept
// commands. The protocol was reverse-engineered by zarpli; constants here
// mirror those in the Arduino reference library.
package z906

import "time"

const (
	BaudRate       = 57600
	DefaultTimeout = 1 * time.Second

	// Frame lengths.
	//
	// Status frames are NOT fixed-length. The third byte (index 2) of every
	// status frame is the payload length; the full wire frame is
	// payload_len + 4 bytes (STX + MODEL + LEN + payload + LRC). The original
	// Arduino library hardcoded 23 and that worked for one specific firmware,
	// but the IoT-Logitech-Z906 fork reads the length byte dynamically and
	// matches more units in the wild.
	StatusHeaderLen   = 3    // STX, MODEL, LEN — read this much, then payload+1
	StatusFrameMaxLen = 0x20 // 32 bytes — generous cap for sanity checks
	AckFrameLen       = 0x05 // ACK after a status-write
	TempFrameLen      = 0x0A // 10 bytes (echo + 9-byte AA frame)

	// MaxVolume is the hardware cap on every level (main, rear, center, sub).
	// The amp silently ignores commands that would push above this.
	MaxVolume = 43
)

// Single-byte commands.
const (
	SelectInput1   byte = 0x02
	SelectInput2   byte = 0x05
	SelectInput3   byte = 0x03
	SelectInput4   byte = 0x04
	SelectInput5   byte = 0x06
	SelectInputAux byte = 0x07

	LevelMainUp     byte = 0x08
	LevelMainDown   byte = 0x09
	LevelSubUp      byte = 0x0A
	LevelSubDown    byte = 0x0B
	LevelCenterUp   byte = 0x0C
	LevelCenterDown byte = 0x0D
	LevelRearUp     byte = 0x0E
	LevelRearDown   byte = 0x0F

	PwmOff byte = 0x10
	PwmOn  byte = 0x11

	SelectEffect3D byte = 0x14
	SelectEffect41 byte = 0x15
	SelectEffect21 byte = 0x16
	SelectEffectNo byte = 0x35

	EepromSave byte = 0x36

	MuteOn  byte = 0x38
	MuteOff byte = 0x39

	BlockInputs    byte = 0x22
	ResetPwrUpTime byte = 0x30
	NoBlockInputs  byte = 0x33
)

// Status-frame field offsets, from the logitech-z906 protocol notes (the most
// authoritative source). Layout for a 24-byte frame with payload length 0x14:
//
//   00: STX (0xAA)
//   01: MODEL (0x0A)
//   02: payload length
//   03: main level (0..43)
//   04: rear level (0..43)
//   05: center level (0..43)
//   06: sub level (0..43)
//   07: current input (0..5 → 1..6)
//   08: MUTE flag (0/1) — display state only, NOT real audio mute
//   09: input 4 effect
//   0A: input 5 effect
//   0B: input 2 effect
//   0C: input 6 (AUX) effect
//   0D: input 1 effect
//   0E: input 3 effect
//   0F: digital signal status (amplifier-encoded)
//   10..13: constants observed as 00 01 05 04 — not yet decoded; may include
//           firmware version on some units. Use the VERSION (0xF0) command
//           if you actually need the firmware version.
//   14: standby (0 = on, 1 = standby)
//   15: unknown (always observed 00)
//   16: auto-standby (0 = enabled, 1 = disabled)
//   <last byte>: LRC checksum (position is len-1, since payload length varies)
const (
	StatusSTX          = 0x00
	StatusModel        = 0x01
	StatusLength       = 0x02
	StatusMainLevel    = 0x03
	StatusReadLevel    = 0x04
	StatusCenterLevel  = 0x05
	StatusSubLevel     = 0x06
	StatusCurrentInput = 0x07
	StatusMuteFlag     = 0x08
	StatusFxInput4     = 0x09
	StatusFxInput5     = 0x0A
	StatusFxInput2     = 0x0B
	StatusFxInputAux   = 0x0C
	StatusFxInput1     = 0x0D
	StatusFxInput3     = 0x0E
	StatusSpdifStatus  = 0x0F
	StatusStandby      = 0x14
	StatusAutoStandby  = 0x16
)

// Single-byte query commands. Replies for these are read directly off the
// wire — they do not return a full status frame.
const (
	GetInputGain byte = 0x2F
	GetTemp      byte = 0x25
	GetPwrUpTime byte = 0x31
	GetStatus    byte = 0x34
)

// Expected magic bytes.
const (
	ExpSTX         byte = 0xAA
	ExpModelStatus byte = 0x0A
	ExpModelTemp   byte = 0x0C
)

// Effect IDs as encoded in the status frame's per-input effect bytes.
const (
	Effect3D byte = 0x00
	Effect21 byte = 0x01
	Effect41 byte = 0x02
	EffectNo byte = 0x03
)

// Speaker mask bits used in the signal-status field.
const (
	SpkNone   byte = 0x00
	SpkAll    byte = 0xFF
	SpkFR     byte = 0x01
	SpkFL     byte = 0x10
	SpkRR     byte = 0x02
	SpkRL     byte = 0x08
	SpkCenter byte = 0x04
	SpkSub    byte = 0x20
)

// LRC computes the longitudinal redundancy check used for status writes.
// The Arduino implementation skips the first and last bytes of the buffer;
// we replicate that exactly.
func LRC(frame []byte) byte {
	var lrc byte
	for i := 1; i < len(frame)-1; i++ {
		lrc -= frame[i]
	}
	return lrc
}
