package modbus

import (
	"encoding/binary"
	"encoding/hex"
	"fmt"
	"strings"
)

// Part is a labelled run of bytes in a frame.
type Part struct {
	Hex     string `json:"hex"`
	Kind    string `json:"kind"` // header, unit, function, address, count, data, check, error, stray
	Name    string `json:"name"`
	Meaning string `json:"meaning"`
}

// HexString formats b as spaced upper-case hexadecimal.
func HexString(b []byte) string {
	s := strings.ToUpper(hex.EncodeToString(b))
	var sb strings.Builder
	for i := 0; i < len(s); i += 2 {
		if i > 0 {
			sb.WriteByte(' ')
		}
		sb.WriteString(s[i : i+2])
	}
	return sb.String()
}

// Explain splits a raw frame into labelled parts. It never fails: bytes it
// cannot place are returned as stray.
func Explain(m Mode, raw []byte, response, wide bool) []Part {
	var parts []Part
	add := func(b []byte, kind, name, format string, a ...any) {
		if len(b) > 0 {
			parts = append(parts, Part{HexString(b), kind, name, fmt.Sprintf(format, a...)})
		}
	}
	be := binary.BigEndian
	b := raw
	switch m {
	case TCP:
		if len(b) < 8 || b[2] != 0 || b[3] != 0 {
			add(b, "stray", "Not a Modbus TCP frame", "%d bytes", len(b))
			return parts
		}
		add(b[:2], "header", "Transaction ID", "%d", be.Uint16(b))
		add(b[2:4], "header", "Protocol ID", "0 is Modbus")
		n := int(be.Uint16(b[4:]))
		note := ""
		if n != len(b)-6 {
			note = fmt.Sprintf(", but %d follow", len(b)-6)
		}
		add(b[4:6], "header", "Length", "%d bytes%s", n, note)
		b = b[6:]
	case ASCII:
		i := strings.LastIndexByte(string(b), ':')
		if i < 0 {
			add(b, "stray", "Not an ASCII frame", "no ':' start character")
			return parts
		}
		add(b[:i], "stray", "Stray bytes", "received before the frame")
		dec, err := hex.DecodeString(strings.TrimRight(string(b[i+1:]), "\r\n"))
		if err != nil || len(dec) < 3 {
			add(b[i:], "stray", "Damaged ASCII frame", "%q", string(b[i:]))
			return parts
		}
		b = dec
	default:
		if len(b) < 4 {
			add(b, "stray", "Too short to be a frame", "%d bytes", len(b))
			return parts
		}
	}
	var check []byte
	if m == ASCII {
		check, b = b[len(b)-1:], b[:len(b)-1]
	} else if m == RTU {
		check, b = b[len(b)-2:], b[:len(b)-2]
	}
	whole := b
	u := unitLen(wide)
	if len(b) <= u {
		add(b, "stray", "Too short", "no function code")
		return parts
	}
	unit := int(b[0])
	if wide {
		unit = int(be.Uint16(b))
	}
	who := fmt.Sprintf("device %d", unit)
	if unit == 0 && m != TCP {
		who = "broadcast to all devices"
	}
	add(b[:u], "unit", "Unit ID", "%s", who)
	p := b[u:]
	explainPDU(p, response, add)
	switch m {
	case ASCII:
		if want := LRC(whole); check[0] == want {
			add(check, "check", "LRC", "correct")
		} else {
			add(check, "error", "LRC", "wrong, expected %02X", want)
		}
	case RTU:
		want := CRC(whole)
		if got := uint16(check[0]) | uint16(check[1])<<8; got == want {
			add(check, "check", "CRC", "correct")
		} else {
			add(check, "error", "CRC", "wrong, expected %02X %02X", byte(want), byte(want>>8))
		}
	}
	return parts
}

func explainPDU(p []byte, response bool, add func([]byte, string, string, string, ...any)) {
	be := binary.BigEndian
	fc := p[0]
	if fc&0x80 != 0 {
		add(p[:1], "error", "Function", "%s, refused (code %d with the error bit)", FunctionName(fc), fc&0x7F)
		if len(p) > 1 {
			e := Exception{fc & 0x7F, p[1]}
			add(p[1:2], "error", "Exception code", "%d, %s", p[1], strings.ToLower(e.Name()))
			add(p[2:], "stray", "Extra bytes", "not expected here")
		}
		return
	}
	add(p[:1], "function", "Function", "%d, %s", fc, strings.ToLower(FunctionName(fc)))
	d := p[1:]
	take := func(n int, kind, name string, f func([]byte) string) bool {
		if len(d) < n {
			add(d, "stray", name, "cut short")
			d = nil
			return false
		}
		add(d[:n], kind, name, "%s", f(d[:n]))
		d = d[n:]
		return true
	}
	addr := func(b []byte) string { return fmt.Sprintf("%d (0x%04X)", be.Uint16(b), be.Uint16(b)) }
	num := func(b []byte) string { return fmt.Sprintf("%d", be.Uint16(b)) }
	one := func(b []byte) string { return fmt.Sprintf("%d", b[0]) }
	size := func(b []byte) string { return fmt.Sprintf("%d bytes", len(b)) }
	rest := func(name string) {
		if len(d) > 0 {
			add(d, "data", name, "%s", size(d))
			d = nil
		}
	}
	switch fc {
	case 1, 2, 3, 4:
		if response {
			if take(1, "count", "Byte count", one) {
				rest("Data")
			}
		} else if take(2, "address", "Start address", addr) {
			take(2, "count", "Quantity", num)
		}
	case 5:
		if take(2, "address", "Coil address", addr) {
			take(2, "data", "State", func(b []byte) string {
				switch be.Uint16(b) {
				case 0xFF00:
					return "on"
				case 0:
					return "off"
				}
				return "invalid, must be FF 00 or 00 00"
			})
		}
	case 6:
		if take(2, "address", "Register address", addr) {
			rest("Value")
		}
	case 8:
		if take(2, "address", "Sub-function", num) {
			rest("Data")
		}
	case 15, 16:
		if take(2, "address", "Start address", addr) && take(2, "count", "Quantity", num) && !response {
			if take(1, "count", "Byte count", one) {
				rest("Data")
			}
		}
	case 22:
		if take(2, "address", "Register address", addr) && take(2, "data", "AND mask", addr) {
			take(2, "data", "OR mask", addr)
		}
	case 23:
		if response {
			if take(1, "count", "Byte count", one) {
				rest("Data")
			}
		} else if take(2, "address", "Read address", addr) && take(2, "count", "Read quantity", num) &&
			take(2, "address", "Write address", addr) && take(2, "count", "Write quantity", num) &&
			take(1, "count", "Byte count", one) {
			rest("Data")
		}
	default:
		rest("Data")
	}
	add(d, "stray", "Extra bytes", "not expected here")
}
