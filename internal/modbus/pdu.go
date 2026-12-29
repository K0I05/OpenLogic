package modbus

import (
	"encoding/binary"
	"errors"
	"fmt"
)

// Function codes.
const (
	FCReadCoils      = 1
	FCReadDiscrete   = 2
	FCReadHolding    = 3
	FCReadInput      = 4
	FCWriteCoil      = 5
	FCWriteRegister  = 6
	FCReadStatus     = 7
	FCDiagnostics    = 8
	FCWriteCoils     = 15
	FCWriteRegisters = 16
	FCReportServerID = 17
	FCMaskWrite      = 22
	FCReadWrite      = 23
	FCDeviceID       = 43
)

var fcNames = map[byte]string{
	1: "Read coils", 2: "Read discrete inputs", 3: "Read holding registers", 4: "Read input registers",
	5: "Write one coil", 6: "Write one register", 7: "Read exception status", 8: "Diagnostics",
	11: "Get event counter", 12: "Get event log", 15: "Write coils", 16: "Write registers",
	17: "Report server ID", 20: "Read file record", 21: "Write file record", 22: "Mask write register",
	23: "Read and write registers", 24: "Read FIFO queue", 43: "Read device identification",
}

// FunctionName names a function code, ignoring the exception bit.
func FunctionName(fc byte) string {
	if n, ok := fcNames[fc&0x7F]; ok {
		return n
	}
	return fmt.Sprintf("Function %d", fc&0x7F)
}

// Exception is an error reply from a device.
type Exception struct {
	Function byte
	Code     byte
}

var exceptions = map[byte][2]string{
	1:  {"Illegal function", "The device does not support this function code, or not in its current state."},
	2:  {"Illegal data address", "At least one requested address does not exist in the device. Check the start address, the count and whether the map is 0-based or 1-based."},
	3:  {"Illegal data value", "The device rejected the count or the value. Try a smaller count, or check the allowed range."},
	4:  {"Device failure", "The device failed while carrying out the request."},
	5:  {"Acknowledge", "The device accepted the request but needs more time. Poll again later."},
	6:  {"Device busy", "The device is busy with a long command. Send the request again later."},
	7:  {"Negative acknowledge", "The device cannot perform the requested program function."},
	8:  {"Memory parity error", "The device found a parity error in its extended memory."},
	10: {"Gateway path unavailable", "The gateway has no route to this unit. Check the gateway's port configuration."},
	11: {"Gateway target did not respond", "The gateway works, but the unit behind it did not answer. Check the unit ID, its wiring and the gateway's serial settings."},
}

// Name is the short name of the exception.
func (e *Exception) Name() string {
	if d, ok := exceptions[e.Code]; ok {
		return d[0]
	}
	return "Unknown exception"
}

// Advice says what usually causes the exception.
func (e *Exception) Advice() string {
	if d, ok := exceptions[e.Code]; ok {
		return d[1]
	}
	return "This code is specific to the vendor. Look it up in the device manual."
}

func (e *Exception) Error() string { return fmt.Sprintf("exception %d: %s", e.Code, e.Name()) }

// IsBitRead reports whether fc reads single bits.
func IsBitRead(fc byte) bool { return fc == FCReadCoils || fc == FCReadDiscrete }

// IsRead reports whether fc is one of the four table reads.
func IsRead(fc byte) bool { return fc >= 1 && fc <= 4 }

// IsWrite reports whether fc changes data in the device.
func IsWrite(fc byte) bool {
	switch fc {
	case 5, 6, 15, 16, 21, 22, 23:
		return true
	}
	return false
}

func u16(vs ...uint16) []byte {
	b := make([]byte, 0, 2*len(vs))
	for _, v := range vs {
		b = binary.BigEndian.AppendUint16(b, v)
	}
	return b
}

// RegisterBytes is 4 for 32-bit Enron registers and 2 otherwise.
func RegisterBytes(wide32 bool) int {
	if wide32 {
		return 4
	}
	return 2
}

// MaxCount is the largest count one read may request.
func MaxCount(fc byte, wide32 bool) int {
	switch {
	case IsBitRead(fc):
		return 2000
	case wide32:
		return 62
	}
	return 125
}

// ReadPDU builds a read request.
func ReadPDU(fc byte, addr uint16, count int, wide32 bool) ([]byte, error) {
	if !IsRead(fc) {
		return nil, fmt.Errorf("function %d is not a table read", fc)
	}
	if max := MaxCount(fc, wide32); count < 1 || count > max {
		return nil, fmt.Errorf("count must be between 1 and %d for this function", max)
	}
	if int(addr)+count > 65536 {
		return nil, errors.New("the range runs past address 65535")
	}
	return append([]byte{fc}, u16(addr, uint16(count))...), nil
}

// PackBits packs bits in Modbus order.
func PackBits(bits []bool) []byte {
	b := make([]byte, (len(bits)+7)/8)
	for i, v := range bits {
		if v {
			b[i/8] |= 1 << (i % 8)
		}
	}
	return b
}

// UnpackBits returns the first n bits of b.
func UnpackBits(b []byte, n int) []bool {
	bits := make([]bool, n)
	for i := range bits {
		bits[i] = i/8 < len(b) && b[i/8]>>(i%8)&1 == 1
	}
	return bits
}

// WriteCoilsPDU builds function 5 or 15.
func WriteCoilsPDU(fc byte, addr uint16, bits []bool) ([]byte, error) {
	if len(bits) == 0 {
		return nil, errors.New("enter at least one value")
	}
	if int(addr)+len(bits) > 65536 {
		return nil, errors.New("the range runs past address 65535")
	}
	if fc == FCWriteCoil {
		if len(bits) != 1 {
			return nil, errors.New("function 5 writes one coil; use function 15 for more")
		}
		v := uint16(0)
		if bits[0] {
			v = 0xFF00
		}
		return append([]byte{fc}, u16(addr, v)...), nil
	}
	if len(bits) > 1968 {
		return nil, errors.New("one request can write at most 1968 coils")
	}
	d := PackBits(bits)
	p := append([]byte{FCWriteCoils}, u16(addr, uint16(len(bits)))...)
	return append(append(p, byte(len(d))), d...), nil
}

// WriteRegistersPDU builds function 6 or 16 from raw register data.
func WriteRegistersPDU(fc byte, addr uint16, data []byte, wide32 bool) ([]byte, error) {
	rb := RegisterBytes(wide32)
	if len(data) == 0 || len(data)%rb != 0 {
		return nil, fmt.Errorf("the data must fill whole %d-bit registers", rb*8)
	}
	n := len(data) / rb
	if int(addr)+n > 65536 {
		return nil, errors.New("the range runs past address 65535")
	}
	if fc == FCWriteRegister {
		if n != 1 {
			return nil, fmt.Errorf("function 6 writes one register but this value needs %d; use function 16", n)
		}
		return append(append([]byte{fc}, u16(addr)...), data...), nil
	}
	if len(data) > 246 {
		return nil, fmt.Errorf("one request can write at most %d registers", 246/rb)
	}
	p := append([]byte{FCWriteRegisters}, u16(addr, uint16(n))...)
	return append(append(p, byte(len(data))), data...), nil
}

// MaskWritePDU builds function 22.
func MaskWritePDU(addr, and, or uint16) []byte {
	return append([]byte{FCMaskWrite}, u16(addr, and, or)...)
}

// CheckResponse verifies that resp answers req. It returns *Exception when
// the device replied with one. flexible accepts read replies whose byte count
// differs from the request, as Enron event and history reads produce.
func CheckResponse(req, resp []byte, wide32, flexible bool) error {
	if len(resp) == 0 {
		return ErrIncomplete
	}
	if resp[0] == req[0]|0x80 {
		if len(resp) < 2 {
			return fmt.Errorf("%w: exception without a code", ErrMalformed)
		}
		return &Exception{Function: req[0], Code: resp[1]}
	}
	if resp[0] != req[0] {
		return fmt.Errorf("%w: reply is for function %d, request was function %d", ErrMalformed, resp[0]&0x7F, req[0])
	}
	switch req[0] {
	case 1, 2, 3, 4, 23:
		if len(resp) < 2 || len(resp) != 2+int(resp[1]) {
			return fmt.Errorf("%w: byte count does not match the data", ErrMalformed)
		}
		if flexible || len(req) < 5 {
			return nil
		}
		n := int(binary.BigEndian.Uint16(req[3:]))
		want := n * RegisterBytes(wide32)
		if IsBitRead(req[0]) {
			want = (n + 7) / 8
		}
		if int(resp[1]) != want {
			return fmt.Errorf("%w: expected %d data bytes, got %d", ErrMalformed, want, resp[1])
		}
	case 5, 6, 22:
		if string(resp) != string(req) {
			return fmt.Errorf("%w: the device confirmed a different address or value", ErrMalformed)
		}
	case 15, 16:
		if len(resp) != 5 || string(resp) != string(req[:5]) {
			return fmt.Errorf("%w: the device confirmed a different range", ErrMalformed)
		}
	}
	return nil
}
