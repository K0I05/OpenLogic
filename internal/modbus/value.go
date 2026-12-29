package modbus

import (
	"encoding/binary"
	"errors"
	"fmt"
	"math"
	"strconv"
	"strings"
)

// Order says how the bytes of a multi-register value arrive, with A as the
// most significant byte.
type Order string

const (
	ABCD Order = "ABCD" // high byte first, high word first (standard)
	CDAB Order = "CDAB" // high byte first, low word first
	BADC Order = "BADC" // low byte first, high word first
	DCBA Order = "DCBA" // low byte first, low word first
)

// Valid reports whether o is a known order.
func (o Order) Valid() bool { return o == ABCD || o == CDAB || o == BADC || o == DCBA }

// arrange converts between wire order and big-endian. It is its own inverse.
func (o Order) arrange(b []byte, text bool) []byte {
	out := append([]byte(nil), b...)
	if o == BADC || o == DCBA {
		for i := 0; i+1 < len(out); i += 2 {
			out[i], out[i+1] = out[i+1], out[i]
		}
	}
	if (o == CDAB || o == DCBA) && !text {
		for i, j := 0, len(out)-2; i < j; i, j = i+2, j-2 {
			out[i], out[i+1], out[j], out[j+1] = out[j], out[j+1], out[i], out[i+1]
		}
	}
	return out
}

// Type is the interpretation of register data.
type Type string

const (
	U16   Type = "u16"
	I16   Type = "i16"
	Hex16 Type = "hex16"
	Bin16 Type = "bin16"
	BCD16 Type = "bcd16"
	U32   Type = "u32"
	I32   Type = "i32"
	F32   Type = "f32"
	Hex32 Type = "hex32"
	BCD32 Type = "bcd32"
	U64   Type = "u64"
	I64   Type = "i64"
	F64   Type = "f64"
	Text  Type = "text"
	Event Type = "event" // 20-byte Enron event record
	Bit   Type = "bit"
)

// Size is the number of bytes a value takes. chars applies to Text only.
func (t Type) Size(chars int) int {
	switch t {
	case U16, I16, Hex16, Bin16, BCD16:
		return 2
	case U32, I32, F32, Hex32, BCD32:
		return 4
	case U64, I64, F64:
		return 8
	case Event:
		return 20
	case Text:
		if chars < 1 {
			chars = 2
		}
		return (chars + 1) / 2 * 2
	}
	return 0
}

// Numeric reports whether scaling and charting make sense for t.
func (t Type) Numeric() bool {
	switch t {
	case U16, I16, BCD16, U32, I32, F32, BCD32, U64, I64, F64:
		return true
	}
	return false
}

// DecodeValue renders wire bytes as text. num is set for numeric types.
func DecodeValue(t Type, wire []byte, o Order) (text string, num float64, err error) {
	b := o.arrange(wire, t == Text)
	if n := t.Size(len(b)); n == 0 || len(b) != n {
		return "", 0, fmt.Errorf("%s does not fit %d bytes", t, len(b))
	}
	var u uint64
	if len(b) <= 8 {
		for _, c := range b {
			u = u<<8 | uint64(c)
		}
	}
	switch t {
	case U16, U32, U64:
		return strconv.FormatUint(u, 10), float64(u), nil
	case I16:
		v := int16(u)
		return strconv.Itoa(int(v)), float64(v), nil
	case I32:
		v := int32(u)
		return strconv.Itoa(int(v)), float64(v), nil
	case I64:
		return strconv.FormatInt(int64(u), 10), float64(int64(u)), nil
	case F32:
		v := math.Float32frombits(uint32(u))
		return strconv.FormatFloat(float64(v), 'g', -1, 32), float64(v), nil
	case F64:
		v := math.Float64frombits(u)
		return strconv.FormatFloat(v, 'g', -1, 64), v, nil
	case Hex16:
		return fmt.Sprintf("0x%04X", u), 0, nil
	case Hex32:
		return fmt.Sprintf("0x%08X", u), 0, nil
	case Bin16:
		return fmt.Sprintf("%04b %04b %04b %04b", u>>12&15, u>>8&15, u>>4&15, u&15), 0, nil
	case BCD16, BCD32:
		s := fmt.Sprintf("%0*X", len(b)*2, u)
		v, err := strconv.ParseUint(s, 10, 64)
		if err != nil {
			return "", 0, fmt.Errorf("0x%s is not valid BCD", s)
		}
		return strconv.FormatUint(v, 10), float64(v), nil
	case Text:
		var sb strings.Builder
		for _, c := range []byte(strings.TrimRight(string(b), "\x00 ")) {
			if c >= 32 && c < 127 {
				sb.WriteByte(c)
			} else {
				fmt.Fprintf(&sb, "\\x%02X", c)
			}
		}
		return sb.String(), 0, nil
	case Event:
		return decodeEvent(b), 0, nil
	}
	return "", 0, fmt.Errorf("unknown data type %q", t)
}

func decodeEvent(b []byte) string {
	f := func(i int) float64 { return float64(math.Float32frombits(binary.BigEndian.Uint32(b[i:]))) }
	bits, reg := binary.BigEndian.Uint16(b), binary.BigEndian.Uint16(b[2:])
	kind := "Alarm"
	if bits&(1<<9) != 0 {
		kind = "Operator change"
	}
	names := []string{"fixed value", "zero scale", "full scale", "work value", "boolean", "fixed/variable flag", "table entry", "system command", "", "", "low-low limit", "low limit", "high limit", "high-high limit", "rate of change", ""}
	var set []string
	for i, n := range names {
		if n != "" && bits>>i&1 == 1 {
			set = append(set, n)
		}
	}
	tm, dt := int(f(4)), int(f(8))
	return fmt.Sprintf("%s (%s) on register %d at 20%02d-%02d-%02d %02d:%02d:%02d, %g to %g",
		kind, strings.Join(set, ", "), reg, dt%100, dt/10000, dt/100%100, tm/10000, tm/100%100, tm%100, f(12), f(16))
}

// ParseInt accepts decimal, 0x hexadecimal and 0b binary, with spaces and
// underscores as separators.
func ParseInt(s string, bits int) (uint64, error) {
	c := strings.NewReplacer(" ", "", "_", "").Replace(strings.TrimSpace(s))
	if c == "" {
		return 0, errors.New("enter a value")
	}
	base := 10
	l := strings.ToLower(c)
	switch {
	case strings.HasPrefix(l, "0x"):
		base, l = 16, l[2:]
	case strings.HasPrefix(l, "0b"):
		base, l = 2, l[2:]
	}
	v, err := strconv.ParseUint(l, base, 64)
	if errors.Is(err, strconv.ErrSyntax) {
		return 0, fmt.Errorf("%q is not a whole number", s)
	}
	if err != nil || (bits < 64 && v>>bits != 0) {
		return 0, fmt.Errorf("%s is too large for %d bits", s, bits)
	}
	return v, nil
}

// EncodeValue converts text to wire bytes. chars is the field length for Text.
func EncodeValue(t Type, s string, o Order, chars int) ([]byte, error) {
	s = strings.TrimSpace(s)
	n := t.Size(chars)
	if n == 0 || t == Event {
		return nil, fmt.Errorf("values of type %q cannot be written", t)
	}
	if t == Text {
		if chars < 1 {
			n = (len(s) + 1) / 2 * 2
			if n == 0 {
				return nil, errors.New("enter some text")
			}
		}
		if len(s) > n {
			return nil, fmt.Errorf("the text is %d characters; the field holds %d", len(s), n)
		}
		b := make([]byte, n)
		copy(b, s)
		return o.arrange(b, true), nil
	}
	bits := n * 8
	var u uint64
	var err error
	switch t {
	case F32, F64:
		v, e := strconv.ParseFloat(s, bits)
		if e != nil {
			if errors.Is(e, strconv.ErrRange) {
				return nil, fmt.Errorf("%s is outside the %d-bit float range", s, bits)
			}
			return nil, fmt.Errorf("%q is not a number", s)
		}
		if t == F32 {
			u = uint64(math.Float32bits(float32(v)))
		} else {
			u = math.Float64bits(v)
		}
	case I16, I32, I64:
		if strings.HasPrefix(strings.ToLower(s), "0x") {
			u, err = ParseInt(s, bits)
			break
		}
		v, e := strconv.ParseInt(strings.ReplaceAll(s, " ", ""), 10, bits)
		if errors.Is(e, strconv.ErrRange) {
			return nil, fmt.Errorf("%s does not fit a signed %d-bit value", s, bits)
		}
		if e != nil {
			return nil, fmt.Errorf("%q is not a whole number", s)
		}
		u = uint64(v)
	case Hex16, Hex32:
		h := s
		if !strings.HasPrefix(strings.ToLower(h), "0x") {
			h = "0x" + h
		}
		u, err = ParseInt(h, bits)
	case Bin16:
		h := s
		if !strings.HasPrefix(strings.ToLower(h), "0b") {
			h = "0b" + h
		}
		u, err = ParseInt(h, bits)
	case BCD16, BCD32:
		u, err = ParseInt(s, 64)
		if err == nil {
			d := strconv.FormatUint(u, 10)
			if len(d) > n*2 {
				return nil, fmt.Errorf("%s has more than %d digits", s, n*2)
			}
			u, err = strconv.ParseUint(d, 16, 64)
		}
	default:
		u, err = ParseInt(s, bits)
	}
	if err != nil {
		return nil, err
	}
	b := make([]byte, 8)
	binary.BigEndian.PutUint64(b, u)
	return o.arrange(b[8-n:], false), nil
}

// ParseBit accepts 0/1, on/off and true/false.
func ParseBit(s string) (bool, error) {
	switch strings.ToLower(strings.TrimSpace(s)) {
	case "1", "on", "true":
		return true, nil
	case "0", "off", "false":
		return false, nil
	}
	return false, fmt.Errorf("%q is not a coil state; use 1 or 0", s)
}

// Notation is how the user writes addresses.
type Notation string

const (
	Zero    Notation = "zero"    // protocol address, 0 to 65535
	One     Notation = "one"     // register number, 1 to 65536
	Modicon Notation = "modicon" // 40001 or 400001 style, table in the first digit
)

func tableDigit(fc byte) int {
	switch fc {
	case FCReadCoils, FCWriteCoil, FCWriteCoils:
		return 0
	case FCReadDiscrete:
		return 1
	case FCReadInput:
		return 3
	}
	return 4
}

// ParseAddress converts what the user typed to a protocol address.
func ParseAddress(s string, n Notation, fc byte) (uint16, error) {
	s = strings.TrimSpace(s)
	v, err := ParseInt(s, 32)
	if err != nil {
		return 0, err
	}
	hex := strings.HasPrefix(strings.ToLower(s), "0x")
	if n == Zero || n == "" || hex { // hexadecimal is always a protocol address
		if v > 65535 {
			return 0, errors.New("the address must be between 0 and 65535")
		}
		return uint16(v), nil
	}
	if n == One {
		if v < 1 || v > 65536 {
			return 0, errors.New("the register number must be between 1 and 65536")
		}
		return uint16(v - 1), nil
	}
	want := uint64(tableDigit(fc))
	digit, rest := v/10000, v%10000
	if len(s) >= 6 {
		digit, rest = v/100000, v%100000
	}
	if digit != want {
		return 0, fmt.Errorf("%s is not in the table that function %d uses; those numbers start with %d", s, fc, want)
	}
	if rest < 1 || rest > 65536 {
		return 0, fmt.Errorf("%s is not a valid register number", s)
	}
	return uint16(rest - 1), nil
}

// FormatAddress is the inverse of ParseAddress.
func FormatAddress(a int, n Notation, fc byte) string {
	switch n {
	case One:
		return strconv.Itoa(a + 1)
	case Modicon:
		if a+1 > 9999 {
			return fmt.Sprintf("%d%05d", tableDigit(fc), a+1)
		}
		return fmt.Sprintf("%d%04d", tableDigit(fc), a+1)
	}
	return strconv.Itoa(a)
}
