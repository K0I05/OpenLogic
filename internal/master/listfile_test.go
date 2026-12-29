package master

import (
	"reflect"
	"strings"
	"testing"

	"github.com/K0I05/OpenLogic/internal/modbus"
)

func TestListFileRoundTrip(t *testing.T) {
	for _, n := range []modbus.Notation{modbus.Zero, modbus.One, modbus.Modicon} {
		a := func(v int, fc byte) string { return modbus.FormatAddress(v, n, fc) }
		p := Poll{Kind: ListKind, Unit: 17, Registers: []Register{
			{ID: "r1", Label: `Level, "north"`, FC: 3, Address: a(0, 3), Type: modbus.I16, Order: modbus.ABCD, Scale: 0.1, Offset: -40, Unit: "°C"},
			{ID: "r2", Label: "Flow", FC: 4, Address: a(12000, 4), Type: modbus.F32, Order: modbus.CDAB, Scale: 1, Unit: "m³/h"},
			{ID: "r3", FC: 3, Address: a(50, 3), Type: modbus.Text, Chars: 10, Order: modbus.BADC, Scale: 1},
			{ID: "r4", Label: "Pump", FC: 1, Address: a(7, 1), Type: modbus.Bit, Order: modbus.ABCD},
			{ID: "r5", Label: "Door", FC: 2, Address: a(9, 2), Type: modbus.Bit, Order: modbus.ABCD},
		}}
		s, err := ListCSV(p, n)
		if err != nil {
			t.Fatal(err)
		}
		q, err := ParseListCSV(s, n)
		if err != nil || q.Unit != 17 || !reflect.DeepEqual(q.Registers, p.Registers) {
			t.Errorf("%s: %v\n%+v\n%+v", n, err, p.Registers, q.Registers)
		}
		// The file says how its addresses are written, whatever the program uses.
		if q, err = ParseListCSV(s, modbus.Zero); err != nil || q.Registers[1].Address != "12000" || q.Registers[3].Address != "7" {
			t.Errorf("%s read as 0-based: %v %+v", n, err, q.Registers)
		}
	}
	p := Poll{Kind: ListKind, Unit: 1, Reg32: true, Registers: []Register{{ID: "r1", FC: 3, Address: "7001", Type: modbus.F32, Order: modbus.ABCD}}}
	s, _ := ListCSV(p, modbus.Zero)
	if q, err := ParseListCSV(s, modbus.Zero); err != nil || !q.Reg32 {
		t.Errorf("32-bit registers: %v %+v", err, q)
	}
}

func TestListFileFromSpreadsheet(t *testing.T) {
	// Semicolons, decimal commas, lost leading zeros and an empty line.
	q, err := ParseListCSV("Name;Address (40001 style);Table;Data type;Scale\r\nLevel;40003;;REAL;0,5\r\n;;;;\r\nPump;1;Coils;;\r\nTemp;30002;;;\r\n", modbus.Zero)
	if err != nil || len(q.Registers) != 3 {
		t.Fatalf("%v %+v", err, q)
	}
	a, b, c := q.Registers[0], q.Registers[1], q.Registers[2]
	if a.Label != "Level" || a.Address != "2" || a.Type != modbus.F32 || a.Scale != 0.5 || b.FC != 1 || b.Address != "0" || c.FC != 4 || c.Address != "1" || c.Type != modbus.U16 {
		t.Errorf("%+v", q.Registers)
	}
	for text, want := range map[string]string{
		"":                             "header",
		"{\"version\":1}":              "Address column",
		"Address\n":                    "no registers",
		"Address\n1\nx\n":              "line 3",
		"Address,Type\n1,quaternion\n": "not a data type",
		"Address,Table\n1,Shelf\n":     "not a table",
		"Address,Unit ID\n1,1\n2,2\n":  "units 1 and 2",
		"Address,Factor\n1,NaN\n":      "not a number",
		"Address,Byte order\n1,AACD\n": "not a byte order",
		"Address,Table\n1,Holding\n2,\"Holding register, 32-bit\"\n": "cannot mix",
	} {
		if _, err := ParseListCSV(text, modbus.Zero); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%q: %v, want %q", text, err, want)
		}
	}
}
