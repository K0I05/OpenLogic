package master

import (
	"context"
	"encoding/hex"
	"strings"
	"testing"
	"time"

	"github.com/K0I05/OpenLogic/internal/modbus"
)

// wire is a connection that plays back prepared bytes after each request.
type wire struct {
	answer func(sent []byte) []byte
	queue  []byte
}

func (w *wire) Write(b []byte) error { w.queue = append(w.queue, w.answer(b)...); return nil }
func (w *wire) Read(b []byte, d time.Duration) (int, error) {
	n := copy(b, w.queue)
	w.queue = w.queue[n:]
	if n == 0 {
		time.Sleep(d)
	}
	return n, nil
}
func (w *wire) Drain()       { w.queue = nil }
func (w *wire) Close() error { return nil }

func raw(s string) []byte { b, _ := hex.DecodeString(strings.ReplaceAll(s, " ", "")); return b }

func rtu(unit uint16, pdu string) []byte {
	b, _ := modbus.Encode(modbus.RTU, modbus.Frame{Unit: unit, PDU: raw(pdu)}, false)
	return b
}

func TestTransactDiagnosis(t *testing.T) {
	good := rtu(1, "03 02 00 2A")
	bad := append([]byte{}, good...)
	bad[3] ^= 8
	ascii, _ := modbus.Encode(modbus.ASCII, modbus.Frame{Unit: 1, PDU: raw("0302002A")}, false)
	cases := []struct {
		name   string
		echo   bool
		answer func([]byte) []byte
		want   Outcome
		hint   string
	}{
		{"plain", false, func([]byte) []byte { return good }, OK, ""},
		{"echo removed", true, func(s []byte) []byte { return append(append([]byte{}, s...), good...) }, OK, ""},
		{"echo option without echo", true, func([]byte) []byte { return good }, OK, ""},
		{"echo noticed", false, func(s []byte) []byte { return append(append([]byte{}, s...), good...) }, OK, "Remove echo"},
		{"stray bytes", false, func([]byte) []byte { return append([]byte{0, 0xF8}, good...) }, OK, "2 stray bytes"},
		{"checksum", false, func([]byte) []byte { return bad }, Damaged, "noise"},
		{"cut short", false, func([]byte) []byte { return good[:4] }, Damaged, "cut off"},
		{"wrong device", false, func([]byte) []byte { return rtu(7, "03 02 00 2A") }, Timeout, "Unit 7 answered"},
		{"wrong framing", false, func([]byte) []byte { return ascii }, Damaged, "Modbus ASCII"},
		{"polarity", false, func([]byte) []byte { return []byte{0, 0, 0, 0, 0, 0} }, Damaged, "polarity"},
		{"silence", false, func([]byte) []byte { return nil }, Timeout, "baud rate"},
		{"refused", false, func([]byte) []byte { return rtu(1, "83 02") }, Exception, "address"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			r := Transact(context.Background(), &wire{answer: c.answer}, 0, 1, raw("03 0000 0001"), Options{Mode: modbus.RTU, Timeout: 300 * time.Millisecond, Echo: c.echo})
			if r.Outcome != c.want || !strings.Contains(strings.Join(r.Hints, " "), c.hint) || (c.hint == "" && len(r.Hints) > 0) {
				t.Errorf("%s %v %q", r.Outcome, r.Err, r.Hints)
			}
		})
	}
}

// The frames are the published Enron examples.
func TestEnronEventAndHistory(t *testing.T) {
	event := Poll{FC: 3, Address: "32", Count: 1, Reg32: true, Type: modbus.Event, Order: modbus.ABCD}
	history := Poll{FC: 3, Address: "701", Count: 10, Reg32: true, Type: modbus.F32, Order: modbus.ABCD}
	for _, c := range []struct {
		p           Poll
		sent, reply string
		values      string
	}{
		{event, "01 03 0020 0001 85C0", "01 03 14 0201 1B5F 483366C0 47EAF800 40800000 40200000 2D08", "Operator change (fixed value) on register 7007 at 2004-12-03 18:37:07, 4 to 2.5"},
		{history, "01 03 02BD 000A 5451", "01 03 14 47EAF800 479C4000 43C8EEAD 4400436B 4287FFFF B61E", "120304|80000|401.86465|513.0534|67.99999"},
	} {
		pdu, flexible, err := c.p.request(modbus.Zero)
		if err != nil || !flexible {
			t.Fatal(err, flexible)
		}
		r := Transact(context.Background(), &wire{answer: func([]byte) []byte { return raw(c.reply) }}, 0, 1, pdu, Options{Mode: modbus.RTU, Timeout: 200 * time.Millisecond, Reg32: true, Flexible: flexible})
		if modbus.HexString(r.Sent) != modbus.HexString(raw(c.sent)) {
			t.Errorf("sent %X, want %s", r.Sent, c.sent)
		}
		var got []string
		for _, row := range decodeRows(c.p, modbus.Zero, r.PDU) {
			got = append(got, row.Value)
		}
		if r.Outcome != OK || strings.Join(got, "|") != c.values {
			t.Errorf("%s %v %q", r.Outcome, r.Err, got)
		}
	}
}
