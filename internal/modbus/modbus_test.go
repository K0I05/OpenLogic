package modbus

import (
	"bytes"
	"encoding/hex"
	"errors"
	"strings"
	"testing"
)

func unhex(t *testing.T, s string) []byte {
	t.Helper()
	b, err := hex.DecodeString(strings.ReplaceAll(s, " ", ""))
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func TestChecksums(t *testing.T) {
	// 01 04 02 FF FF B8 80 and 02 07 41 12 are the well-known CRC examples.
	if c := CRC(unhex(t, "010402FFFF")); c != 0x80B8 {
		t.Errorf("CRC = %04X", c)
	}
	if c := CRC([]byte{2, 7}); c != 0x1241 {
		t.Errorf("CRC = %04X", c)
	}
	if l := LRC(unhex(t, "010300000001")); l != 0xFB {
		t.Errorf("LRC = %02X", l)
	}
}

func TestEncodeDecodeAllModes(t *testing.T) {
	req, _ := ReadPDU(3, 107, 3, false)
	resp := unhex(t, "0306022B00000064")
	for _, m := range []Mode{TCP, RTU, ASCII} {
		for _, wide := range []bool{false, true} {
			if m == TCP && wide {
				continue
			}
			unit := uint16(17)
			if wide {
				unit = 513
			}
			for _, c := range []struct {
				pdu []byte
				dec func(Mode, []byte, bool) (Frame, int, error)
			}{{req, DecodeRequest}, {resp, DecodeResponse}} {
				raw, err := Encode(m, Frame{TxID: 9, Unit: unit, PDU: c.pdu}, wide)
				if err != nil {
					t.Fatal(err)
				}
				for i := 0; i < len(raw); i++ {
					if _, _, err := c.dec(m, raw[:i], wide); !errors.Is(err, ErrIncomplete) {
						t.Fatalf("%s: prefix of %d bytes gave %v", m, i, err)
					}
				}
				f, n, err := c.dec(m, raw, wide)
				if err != nil || n != len(raw) || f.Unit != unit || !bytes.Equal(f.PDU, c.pdu) {
					t.Errorf("%s wide=%v: %+v %d %v", m, wide, f, n, err)
				}
			}
		}
	}
}

func TestDamagedFrames(t *testing.T) {
	raw, _ := Encode(RTU, Frame{Unit: 1, PDU: unhex(t, "03020001")}, false)
	raw[3] ^= 1
	if _, _, err := DecodeResponse(RTU, raw, false); !errors.Is(err, ErrChecksum) {
		t.Errorf("RTU: %v", err)
	}
	raw[3] ^= 1
	if f, s, _, ok := FindRTU(append([]byte{0, 0xFF}, raw...), false, true); !ok || s != 2 || f.Unit != 1 {
		t.Errorf("stray bytes: %v %v %v", f, s, ok)
	}
	if _, _, err := DecodeResponse(ASCII, []byte(":0103020001F8\r\n"), false); !errors.Is(err, ErrChecksum) {
		t.Errorf("ASCII: %v", err)
	}
}

func TestEnronWidths(t *testing.T) {
	// FC06 with a 32-bit register is two bytes longer than the standard frame.
	p, err := WriteRegistersPDU(6, 7001, unhex(t, "42C80000"), true)
	if err != nil || len(p) != 7 {
		t.Fatalf("%X %v", p, err)
	}
	raw, _ := Encode(RTU, Frame{Unit: 1, PDU: p}, false)
	if f, _, err := DecodeRequest(RTU, raw, false); err != nil || !bytes.Equal(f.PDU, p) {
		t.Errorf("%v %v", f, err)
	}
	r, _ := ReadPDU(3, 7001, 2, true)
	if err := CheckResponse(r, append([]byte{3, 8}, make([]byte, 8)...), true, false); err != nil {
		t.Error(err)
	}
	if err := CheckResponse(r, append([]byte{3, 4}, make([]byte, 4)...), true, false); err == nil {
		t.Error("short 32-bit reply accepted")
	}
}

func TestValuesRoundTrip(t *testing.T) {
	cases := []struct {
		t    Type
		text string
	}{
		{U16, "65535"}, {I16, "-32768"}, {Hex16, "0xBEEF"}, {Bin16, "1010 0000 0000 0101"}, {BCD16, "9876"},
		{U32, "4294967295"}, {I32, "-2147483648"}, {F32, "-12.625"}, {F32, "0.1"}, {Hex32, "0xDEADBEEF"}, {BCD32, "12345678"},
		{U64, "18446744073709551615"}, {I64, "-9223372036854775808"}, {F64, "3.141592653589793"}, {Text, "PUMP-1"},
	}
	for _, c := range cases {
		for _, o := range []Order{ABCD, CDAB, BADC, DCBA} {
			b, err := EncodeValue(c.t, c.text, o, 0)
			if err != nil {
				t.Errorf("%s %s: %v", c.t, o, err)
				continue
			}
			if got, _, err := DecodeValue(c.t, b, o); err != nil || got != c.text {
				t.Errorf("%s %s: %q %v, want %q", c.t, o, got, err, c.text)
			}
		}
	}
}

func TestByteOrders(t *testing.T) {
	for o, want := range map[Order]string{ABCD: "42C80000", CDAB: "000042C8", BADC: "C8420000", DCBA: "0000C842"} {
		b, _ := EncodeValue(F32, "100", o, 0)
		if hex.EncodeToString(b) != strings.ToLower(want) {
			t.Errorf("%s: %X, want %s", o, b, want)
		}
	}
}

func TestEncodeRejects(t *testing.T) {
	for _, c := range []struct {
		t Type
		s string
	}{{U16, "65536"}, {U16, "-1"}, {I16, "40000"}, {F32, "abc"}, {F32, "1e99"}, {BCD16, "10000"}, {U32, ""}, {U16, "1.5"}} {
		if b, err := EncodeValue(c.t, c.s, ABCD, 0); err == nil {
			t.Errorf("%s %q accepted as %X", c.t, c.s, b)
		}
	}
}

func TestAddresses(t *testing.T) {
	ok := []struct {
		s    string
		n    Notation
		fc   byte
		want uint16
	}{
		{"0", Zero, 3, 0}, {"0x6B", Zero, 3, 107}, {"1", One, 3, 0}, {"65536", One, 3, 65535},
		{"40001", Modicon, 3, 0}, {"400001", Modicon, 16, 0}, {"465536", Modicon, 3, 65535},
		{"30010", Modicon, 4, 9}, {"10001", Modicon, 2, 0}, {"1", Modicon, 1, 0}, {"00001", Modicon, 5, 0}, {"000001", Modicon, 1, 0},
	}
	for _, c := range ok {
		if a, err := ParseAddress(c.s, c.n, c.fc); err != nil || a != c.want {
			t.Errorf("%s %s fc%d: %d %v", c.s, c.n, c.fc, a, err)
		}
	}
	for _, c := range []struct {
		s  string
		n  Notation
		fc byte
	}{{"65536", Zero, 3}, {"0", One, 3}, {"30001", Modicon, 3}, {"40000", Modicon, 3}, {"x", Zero, 3}} {
		if a, err := ParseAddress(c.s, c.n, c.fc); err == nil {
			t.Errorf("%s %s accepted as %d", c.s, c.n, a)
		}
	}
	for _, fc := range []byte{1, 2, 3, 4} {
		for _, n := range []Notation{Zero, One, Modicon} {
			for _, a := range []int{0, 9998, 9999, 65535} {
				if g, err := ParseAddress(FormatAddress(a, n, fc), n, fc); err != nil || int(g) != a {
					t.Errorf("%s fc%d %d: %s gave %d %v", n, fc, a, FormatAddress(a, n, fc), g, err)
				}
			}
		}
	}
}

func TestEventRecord(t *testing.T) {
	s, _, err := DecodeValue(Event, unhex(t, "0201 1B5F 483366C0 47EAF800 40800000 40200000"), ABCD)
	want := "Operator change (fixed value) on register 7007 at 2004-12-03 18:37:07, 4 to 2.5"
	if err != nil || s != want {
		t.Errorf("%q %v", s, err)
	}
}

func TestExplainCoversEveryByte(t *testing.T) {
	for _, c := range []struct {
		m    Mode
		raw  string
		resp bool
	}{
		{TCP, "000100000006110300 6B0003", false}, {RTU, "110306AE415652434049AD", true}, {RTU, "018302C0F1", true},
		{RTU, "0110000100020400 0A01021110", false}, {RTU, "01", true}, {TCP, "0102", true},
	} {
		raw := unhex(t, c.raw)
		var got []string
		for _, p := range Explain(c.m, raw, c.resp, false) {
			got = append(got, p.Hex)
		}
		if strings.Join(got, " ") != HexString(raw) {
			t.Errorf("%s: %v", c.raw, got)
		}
	}
}

func FuzzDecode(f *testing.F) {
	f.Add([]byte{1, 3, 2, 0, 1, 0x79, 0x84})
	f.Add([]byte(":010300000001FB\r\n"))
	f.Fuzz(func(t *testing.T, b []byte) {
		for _, m := range []Mode{TCP, RTU, ASCII} {
			for _, w := range []bool{false, true} {
				DecodeRequest(m, b, w)
				DecodeResponse(m, b, w)
				Explain(m, b, true, w)
				Explain(m, b, false, w)
			}
		}
		FindRTU(b, false, true)
	})
}
