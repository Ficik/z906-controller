package z906

import "fmt"

// Input identifies one of the six selectable inputs.
type Input int

const (
	InputUnknown Input = 0
	Input1       Input = 1 // TRS 5.1
	Input2       Input = 2 // RCA 2.0
	Input3       Input = 3 // Optical 1
	Input4       Input = 4 // Optical 2
	Input5       Input = 5 // Coaxial
	InputAux     Input = 6 // TRS 2.0 (console)
)

func (i Input) String() string {
	switch i {
	case Input1:
		return "trs-5.1"
	case Input2:
		return "rca-2.0"
	case Input3:
		return "optical-1"
	case Input4:
		return "optical-2"
	case Input5:
		return "coaxial"
	case InputAux:
		return "aux"
	}
	return "unknown"
}

// ParseInput accepts either the numeric form ("1".."5", "6") or the named
// form ("aux", "rca", etc.) and returns the matching Input.
func ParseInput(s string) (Input, error) {
	switch s {
	case "1", "trs", "trs-5.1":
		return Input1, nil
	case "2", "rca", "rca-2.0":
		return Input2, nil
	case "3", "optical-1", "opt1":
		return Input3, nil
	case "4", "optical-2", "opt2":
		return Input4, nil
	case "5", "coaxial", "coax":
		return Input5, nil
	case "6", "aux", "trs-2.0":
		return InputAux, nil
	}
	return InputUnknown, fmt.Errorf("unknown input %q", s)
}

// CommandForInput returns the single-byte select command for the given input.
func CommandForInput(in Input) (byte, error) {
	switch in {
	case Input1:
		return SelectInput1, nil
	case Input2:
		return SelectInput2, nil
	case Input3:
		return SelectInput3, nil
	case Input4:
		return SelectInput4, nil
	case Input5:
		return SelectInput5, nil
	case InputAux:
		return SelectInputAux, nil
	}
	return 0, fmt.Errorf("invalid input %d", in)
}

// Effect names the active DSP effect for an input.
type Effect string

const (
	EffectName3D   Effect = "3d"
	EffectName21   Effect = "2.1"
	EffectName41   Effect = "4.1"
	EffectNameNone Effect = "none"
)

func effectFromByte(b byte) Effect {
	switch b {
	case Effect3D:
		return EffectName3D
	case Effect21:
		return EffectName21
	case Effect41:
		return EffectName41
	}
	return EffectNameNone
}

// CommandForEffect returns the single-byte command that switches the *current*
// input to the requested effect.
func CommandForEffect(e Effect) (byte, error) {
	switch e {
	case EffectName3D:
		return SelectEffect3D, nil
	case EffectName21:
		return SelectEffect21, nil
	case EffectName41:
		return SelectEffect41, nil
	case EffectNameNone:
		return SelectEffectNo, nil
	}
	return 0, fmt.Errorf("unknown effect %q", e)
}

// Status is a parsed view of a status frame.
type Status struct {
	MainLevel    int   `json:"main_level"`     // 0..43
	RearLevel    int   `json:"rear_level"`     // 0..43
	CenterLevel  int   `json:"center_level"`   // 0..43
	SubLevel     int   `json:"sub_level"`      // 0..43
	CurrentInput Input `json:"current_input"`
	MuteFlag     bool  `json:"mute_flag"` // display flag only — not real audio mute
	Effects      struct {
		Input1 Effect `json:"input_1"`
		Input2 Effect `json:"input_2"`
		Input3 Effect `json:"input_3"`
		Input4 Effect `json:"input_4"`
		Input5 Effect `json:"input_5"`
		Aux    Effect `json:"aux"`
	} `json:"effects"`
	SignalStatus byte   `json:"signal_status"` // amplifier-encoded; see protocol.rst
	Standby      bool   `json:"standby"`
	AutoStandby  bool   `json:"auto_standby"`
	RawFrame     string `json:"raw_frame,omitempty"` // uppercase hex, space-separated
}

// ParseStatus decodes a status frame. The frame length is variable: byte 2
// carries the payload length and total wire size is payload+4. Callers should
// verify the LRC against the raw wire bytes before parsing.
func ParseStatus(frame []byte) (Status, error) {
	if len(frame) < StatusAutoStandby+2 { // need auto-standby byte + checksum
		return Status{}, fmt.Errorf("status frame: too short (%d bytes)", len(frame))
	}
	if frame[StatusSTX] != ExpSTX {
		return Status{}, fmt.Errorf("status frame: bad STX 0x%02X", frame[StatusSTX])
	}
	if frame[StatusModel] != ExpModelStatus {
		return Status{}, fmt.Errorf("status frame: bad model 0x%02X", frame[StatusModel])
	}

	s := Status{
		MainLevel:    int(frame[StatusMainLevel]),
		RearLevel:    int(frame[StatusReadLevel]),
		CenterLevel:  int(frame[StatusCenterLevel]),
		SubLevel:     int(frame[StatusSubLevel]),
		CurrentInput: Input(frame[StatusCurrentInput]) + 1,
		MuteFlag:     frame[StatusMuteFlag] != 0,
		SignalStatus: frame[StatusSpdifStatus],
		Standby:      frame[StatusStandby] != 0,
		AutoStandby:  frame[StatusAutoStandby] == 0, // 0 = enabled per spec
	}
	s.Effects.Input1 = effectFromByte(frame[StatusFxInput1])
	s.Effects.Input2 = effectFromByte(frame[StatusFxInput2])
	s.Effects.Input3 = effectFromByte(frame[StatusFxInput3])
	s.Effects.Input4 = effectFromByte(frame[StatusFxInput4])
	s.Effects.Input5 = effectFromByte(frame[StatusFxInput5])
	s.Effects.Aux = effectFromByte(frame[StatusFxInputAux])
	s.RawFrame = formatHex(frame)
	return s, nil
}

func formatHex(b []byte) string {
	if len(b) == 0 {
		return ""
	}
	out := make([]byte, 0, len(b)*3-1)
	const hex = "0123456789ABCDEF"
	for i, v := range b {
		if i > 0 {
			out = append(out, ' ')
		}
		out = append(out, hex[v>>4], hex[v&0xF])
	}
	return string(out)
}
