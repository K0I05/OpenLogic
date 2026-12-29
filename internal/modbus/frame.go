// Package modbus implements Modbus framing, PDUs, value encoding and
// frame explanation. It performs no I/O.
package modbus

import (
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"strings"
)

// Mode is the framing used on the wire.
type Mode string

const (
	TCP   Mode = "tcp"   // MBAP header, no checksum
	RTU   Mode = "rtu"   // binary with CRC-16
	ASCII Mode = "ascii" // ':' hex LRC CR LF
)

// Valid reports whether m is a known framing.
func (m Mode) Valid() bool { return m == TCP || m == RTU || m == ASCII }

// MaxPDU is the largest PDU the specification allows.
const MaxPDU = 253

var (
	ErrIncomplete = errors.New("frame is incomplete")
	ErrChecksum   = errors.New("checksum does not match")
	ErrMalformed  = errors.New("frame is malformed")
)

// Frame is one Modbus message without its wire framing.
type Frame struct {
	TxID uint16 // Modbus TCP only
	Unit uint16 // above 255 only with two-byte unit IDs
	PDU  []byte // function code followed by data
}

// CRC returns the Modbus RTU CRC-16 of b.
func CRC(b []byte) uint16 {
	crc := uint16(0xFFFF)
	for _, v := range b {
		crc ^= uint16(v)
		for i := 0; i < 8; i++ {
			if crc&1 != 0 {
				crc = crc>>1 ^ 0xA001
			} else {
				crc >>= 1
			}
		}
	}
	return crc
}

// LRC returns the Modbus ASCII checksum of b.
func LRC(b []byte) byte {
	var sum byte
	for _, v := range b {
		sum += v
	}
	return -sum
}

func unitBytes(unit uint16, wide bool) []byte {
	if wide {
		return []byte{byte(unit >> 8), byte(unit)}
	}
	return []byte{byte(unit)}
}

func unitLen(wide bool) int {
	if wide {
		return 2
	}
	return 1
}

// Encode wraps f for transmission. wide selects two-byte unit IDs, a
// non-standard extension used by some RTU and ASCII devices.
func Encode(m Mode, f Frame, wide bool) ([]byte, error) {
	if len(f.PDU) == 0 {
		return nil, errors.New("message has no function code")
	}
	if f.Unit > 255 && !wide {
		return nil, fmt.Errorf("unit ID %d needs two-byte unit IDs", f.Unit)
	}
	switch m {
	case TCP:
		if wide {
			return nil, errors.New("Modbus TCP has no two-byte unit IDs")
		}
		if len(f.PDU) > MaxPDU {
			return nil, fmt.Errorf("message is %d bytes; the limit is %d", len(f.PDU), MaxPDU)
		}
		b := make([]byte, 7, 7+len(f.PDU))
		binary.BigEndian.PutUint16(b[0:], f.TxID)
		binary.BigEndian.PutUint16(b[4:], uint16(len(f.PDU)+1))
		b[6] = byte(f.Unit)
		return append(b, f.PDU...), nil
	case RTU:
		b := append(unitBytes(f.Unit, wide), f.PDU...)
		c := CRC(b)
		return append(b, byte(c), byte(c>>8)), nil
	case ASCII:
		b := append(unitBytes(f.Unit, wide), f.PDU...)
		b = append(b, LRC(b))
		return []byte(":" + strings.ToUpper(hex.EncodeToString(b)) + "\r\n"), nil
	}
	return nil, fmt.Errorf("unknown framing %q", m)
}

// decodeTCP reads one MBAP frame from the start of b.
func decodeTCP(b []byte) (Frame, int, error) {
	if len(b) < 8 {
		return Frame{}, 0, ErrIncomplete
	}
	if b[2] != 0 || b[3] != 0 {
		return Frame{}, 0, fmt.Errorf("%w: protocol ID is not 0", ErrMalformed)
	}
	n := int(binary.BigEndian.Uint16(b[4:]))
	if n < 2 || n > MaxPDU+1 {
		return Frame{}, 0, fmt.Errorf("%w: length field is %d", ErrMalformed, n)
	}
	if len(b) < 6+n {
		return Frame{}, 0, ErrIncomplete
	}
	return Frame{
		TxID: binary.BigEndian.Uint16(b),
		Unit: uint16(b[6]),
		PDU:  append([]byte(nil), b[7:6+n]...),
	}, 6 + n, nil
}

// decodeASCII reads one ASCII frame starting at the first ':' in b. The
// returned count covers any noise before the colon as well.
func decodeASCII(b []byte, wide bool) (Frame, int, error) {
	start := -1
	for i, c := range b {
		if c == ':' {
			start = i
		}
		if c == '\n' && start >= 0 {
			body := strings.TrimRight(string(b[start+1:i]), "\r")
			raw, err := hex.DecodeString(body)
			if err != nil {
				return Frame{}, i + 1, fmt.Errorf("%w: characters are not hexadecimal", ErrMalformed)
			}
			u := unitLen(wide)
			if len(raw) < u+2 {
				return Frame{}, i + 1, fmt.Errorf("%w: too short", ErrMalformed)
			}
			if LRC(raw[:len(raw)-1]) != raw[len(raw)-1] {
				return Frame{}, i + 1, ErrChecksum
			}
			return frameFrom(raw[:len(raw)-1], u), i + 1, nil
		}
	}
	return Frame{}, 0, ErrIncomplete
}

func frameFrom(b []byte, u int) Frame {
	f := Frame{Unit: uint16(b[0])}
	if u == 2 {
		f.Unit = binary.BigEndian.Uint16(b)
	}
	f.PDU = append([]byte(nil), b[u:]...)
	return f
}

func crcOK(b []byte) bool {
	n := len(b)
	return n >= 4 && CRC(b[:n-2]) == uint16(b[n-2])|uint16(b[n-1])<<8
}

// responseLens returns candidate PDU lengths for the response starting at p,
// or nil when more bytes are needed or the function is unknown.
func responseLens(p []byte) (lens []int, known bool) {
	if len(p) == 0 {
		return nil, true
	}
	if p[0]&0x80 != 0 {
		return []int{2}, true
	}
	switch p[0] {
	case 1, 2, 3, 4, 12, 17, 20, 21, 23:
		if len(p) < 2 {
			return nil, true
		}
		return []int{2 + int(p[1])}, true
	case 5, 15, 16, 8, 11:
		return []int{5}, true
	case 6:
		return []int{5, 7}, true // 7 with a 32-bit Enron register
	case 7:
		return []int{2}, true
	case 22:
		return []int{7}, true
	case 24:
		if len(p) < 3 {
			return nil, true
		}
		return []int{3 + int(binary.BigEndian.Uint16(p[1:]))}, true
	case 43:
		return deviceIDLen(p), true
	}
	return nil, false
}

func deviceIDLen(p []byte) []int {
	if len(p) < 7 {
		return nil
	}
	n := 7
	for i := 0; i < int(p[6]); i++ {
		if len(p) < n+2 {
			return nil
		}
		n += 2 + int(p[n+1])
	}
	return []int{n}
}

// requestLens is responseLens for requests.
func requestLens(p []byte) (lens []int, known bool) {
	if len(p) == 0 {
		return nil, true
	}
	switch p[0] {
	case 1, 2, 3, 4, 5, 8:
		return []int{5}, true
	case 6:
		return []int{5, 7}, true
	case 7, 11, 12, 17:
		return []int{1}, true
	case 15, 16:
		if len(p) < 6 {
			return nil, true
		}
		return []int{6 + int(p[5])}, true
	case 22:
		return []int{7}, true
	case 23:
		if len(p) < 10 {
			return nil, true
		}
		return []int{10 + int(p[9])}, true
	case 20, 21:
		if len(p) < 2 {
			return nil, true
		}
		return []int{2 + int(p[1])}, true
	case 24:
		return []int{3}, true
	case 43:
		return []int{4}, true
	}
	return nil, false
}

func decodeRTU(b []byte, wide bool, lensOf func([]byte) ([]int, bool)) (Frame, int, error) {
	u := unitLen(wide)
	if len(b) <= u {
		return Frame{}, 0, ErrIncomplete
	}
	lens, _ := lensOf(b[u:])
	if len(lens) == 0 {
		return Frame{}, 0, ErrIncomplete
	}
	waiting := false
	for _, l := range lens {
		n := u + l + 2
		if len(b) < n {
			waiting = true
			continue
		}
		if crcOK(b[:n]) {
			return frameFrom(b[:n-2], u), n, nil
		}
	}
	if waiting {
		return Frame{}, 0, ErrIncomplete
	}
	return Frame{}, 0, ErrChecksum
}

// DecodeResponse reads one response from the start of b and returns how many
// bytes it used. ErrIncomplete means more bytes may complete it.
func DecodeResponse(m Mode, b []byte, wide bool) (Frame, int, error) {
	switch m {
	case TCP:
		return decodeTCP(b)
	case ASCII:
		return decodeASCII(b, wide)
	}
	return decodeRTU(b, wide, responseLens)
}

// DecodeRequest reads one request from the start of b.
func DecodeRequest(m Mode, b []byte, wide bool) (Frame, int, error) {
	switch m {
	case TCP:
		return decodeTCP(b)
	case ASCII:
		return decodeASCII(b, wide)
	}
	return decodeRTU(b, wide, requestLens)
}

// DecodeWhole treats all of b as a single RTU frame. It is used when the line
// went quiet and the function code gives no length.
func DecodeWhole(b []byte, wide bool) (Frame, error) {
	if len(b) < unitLen(wide)+3 {
		return Frame{}, ErrIncomplete
	}
	if !crcOK(b) {
		return Frame{}, ErrChecksum
	}
	return frameFrom(b[:len(b)-2], unitLen(wide)), nil
}

// FindRTU looks for a valid RTU frame that starts after some stray bytes.
func FindRTU(b []byte, wide bool, response bool) (f Frame, start, end int, ok bool) {
	dec := requestLens
	if response {
		dec = responseLens
	}
	for i := 1; i+4 <= len(b); i++ {
		if f, n, err := decodeRTU(b[i:], wide, dec); err == nil {
			return f, i, i + n, true
		}
	}
	return Frame{}, 0, 0, false
}
