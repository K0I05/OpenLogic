package master

import (
	"bytes"
	"encoding/csv"
	"errors"
	"fmt"
	"io"
	"slices"
	"strconv"
	"strings"

	"github.com/K0I05/OpenLogic/internal/modbus"
)

// Register lists are stored as CSV, so that a register map can be prepared or
// changed in a spreadsheet.

var tableNames = map[byte]string{1: "Coil", 2: "Discrete input", 3: "Holding register", 4: "Input register"}

const wideTable = ", 32-bit" // Enron registers

var typeNames = []struct {
	t    modbus.Type
	name string
	also []string
}{
	{modbus.U16, "Unsigned 16", []string{"uint16", "uint", "word"}}, {modbus.I16, "Signed 16", []string{"int16", "int"}},
	{modbus.Hex16, "Hex 16", nil}, {modbus.Bin16, "Binary 16", nil}, {modbus.BCD16, "BCD 16", nil},
	{modbus.U32, "Unsigned 32", []string{"uint32", "udint", "dword"}}, {modbus.I32, "Signed 32", []string{"int32", "dint"}},
	{modbus.F32, "Float 32", []string{"float", "real", "float32"}}, {modbus.Hex32, "Hex 32", nil}, {modbus.BCD32, "BCD 32", nil},
	{modbus.U64, "Unsigned 64", []string{"uint64"}}, {modbus.I64, "Signed 64", []string{"int64"}},
	{modbus.F64, "Float 64", []string{"double", "lreal", "float64"}}, {modbus.Text, "Text", []string{"string"}},
	{modbus.Bit, "Bit", []string{"bool", "boolean"}},
}

var addressHeads = map[modbus.Notation]string{modbus.Zero: "Address (0-based)", modbus.One: "Address (1-based)", modbus.Modicon: "Address (40001 style)"}

// plain drops case, spaces and punctuation, so that small differences in a
// hand-made file do not matter.
func plain(s string) string {
	return strings.Map(func(r rune) rune {
		if r >= 'a' && r <= 'z' || r >= '0' && r <= '9' {
			return r
		}
		return -1
	}, strings.ToLower(s))
}

func number(v float64) string { return strconv.FormatFloat(v, 'g', -1, 64) }

// tableOf tells which table a number such as 40001 belongs to.
func tableOf(s string) byte {
	if len(s) >= 5 {
		switch s[0] {
		case '1':
			return 2
		case '3':
			return 4
		case '4':
			return 3
		}
	}
	return 1
}

// ListCSV writes a register list as a file.
func ListCSV(p Poll, n modbus.Notation) (string, error) {
	var b bytes.Buffer
	b.WriteString("\ufeff") // tells Excel that the file is UTF-8
	w := csv.NewWriter(&b)
	_ = w.Write([]string{"Label", "Unit ID", "Table", addressHeads[n], "Type", "Characters", "Byte order", "Factor", "Offset", "Unit"})
	for _, r := range p.Registers {
		table, chars, order, factor, offset := tableNames[r.FC], "", "", "", ""
		kind := string(r.Type)
		for _, t := range typeNames {
			if t.t == r.Type {
				kind = t.name
			}
		}
		if !modbus.IsBitRead(r.FC) {
			if p.Reg32 {
				table += wideTable
			}
			if order = string(r.Order); r.Type == modbus.Text {
				chars = strconv.Itoa(max(r.Chars, 2))
			}
			if factor = "1"; r.Scale != 0 {
				factor = number(r.Scale)
			}
			offset = number(r.Offset)
		}
		_ = w.Write([]string{r.Label, strconv.Itoa(p.Unit), table, r.Address, kind, chars, order, factor, offset, r.Unit})
	}
	w.Flush()
	return b.String(), w.Error()
}

// ParseListCSV reads a register list and writes its addresses in notation n.
// Only an address column is required.
func ParseListCSV(text string, n modbus.Notation) (Poll, error) {
	p := Poll{Kind: ListKind, Unit: 1, FC: 3, Order: modbus.ABCD, Type: modbus.U16, IntervalMs: 1000, Enabled: true}
	text = strings.TrimPrefix(text, "\ufeff")
	head, _, _ := strings.Cut(text, "\n")
	c := csv.NewReader(strings.NewReader(text))
	c.FieldsPerRecord, c.LazyQuotes = -1, true
	for _, d := range ";\t" { // spreadsheets in some languages do not use commas
		if strings.Count(head, string(d)) > strings.Count(head, string(c.Comma)) {
			c.Comma = d
		}
	}
	names, err := c.Read()
	if err != nil {
		return p, errors.New("this is not a register list: it has no header line")
	}
	col, from := map[string]int{}, n
	for i, h := range names {
		k := plain(h)
		switch k {
		case "name", "tag", "description":
			k = "label"
		case "datatype":
			k = "type"
		case "scale":
			k = "factor"
		case "units":
			k = "unit"
		}
		for f, t := range addressHeads {
			if k == plain(t) {
				k, from = "address", f
			}
		}
		if _, ok := col[k]; !ok {
			col[k] = i
		}
	}
	if _, ok := col["address"]; !ok {
		return p, errors.New("this is not a register list: it has no Address column")
	}
	unitSet, wideSet := false, false
	for {
		rec, err := c.Read()
		if err == io.EOF {
			break
		}
		if err != nil {
			return p, fmt.Errorf("the file could not be read: %w", err)
		}
		if strings.TrimSpace(strings.Join(rec, "")) == "" {
			continue
		}
		line, _ := c.FieldPos(0)
		get := func(k string) string {
			if i, ok := col[k]; ok && i < len(rec) {
				return strings.TrimSpace(rec[i])
			}
			return ""
		}
		bad := func(format string, a ...any) (Poll, error) {
			return p, fmt.Errorf("line %d: %w", line, fmt.Errorf(format, a...))
		}
		r := Register{ID: fmt.Sprintf("r%d", len(p.Registers)+1), Label: get("label"), Address: get("address"), Unit: get("unit"), Order: modbus.ABCD}

		if s := get("unitid"); s != "" {
			u, err := strconv.Atoi(s)
			if err != nil {
				return bad("%q is not a unit ID", s)
			}
			if unitSet && u != p.Unit {
				return bad("one list reads one device, but this file has units %d and %d. Save a file for each", p.Unit, u)
			}
			p.Unit, unitSet = u, true
		}

		table := plain(get("table"))
		wide := strings.HasSuffix(table, "32bit")
		table = strings.TrimSuffix(strings.TrimSuffix(table, "32bit"), "s")
		switch table {
		case "coil", "1", "01":
			r.FC = 1
		case "discreteinput", "discrete", "2", "02":
			r.FC = 2
		case "holdingregister", "holding", "3", "03":
			r.FC = 3
		case "inputregister", "input", "4", "04":
			r.FC = 4
		case "":
			r.FC = 3
			if from == modbus.Modicon {
				r.FC = tableOf(r.Address)
			}
		default:
			return bad("%q is not a table. Use Coil, Discrete input, Holding register or Input register", get("table"))
		}
		if from == modbus.Modicon && r.FC == 1 && r.Address != "" && len(r.Address) < 6 {
			// Spreadsheets drop the leading zeros of coil numbers.
			r.Address = strings.Repeat("0", 6-len(r.Address)) + r.Address
		}
		addr, err := modbus.ParseAddress(r.Address, from, r.FC)
		if err != nil {
			return bad("%w", err)
		}
		r.Address = modbus.FormatAddress(int(addr), n, r.FC)

		if modbus.IsBitRead(r.FC) {
			r.Type = modbus.Bit
			p.Registers = append(p.Registers, r)
			continue
		}
		if wideSet && wide != p.Reg32 {
			return bad("one list cannot mix 16-bit and 32-bit registers")
		}
		p.Reg32, wideSet = wide, true
		if s := plain(get("type")); s == "" {
			if r.Type = modbus.U16; wide {
				r.Type = modbus.F32
			}
		} else {
			for _, t := range typeNames {
				if t.t != modbus.Bit && (s == string(t.t) || s == plain(t.name) || slices.Contains(t.also, s)) {
					r.Type = t.t
				}
			}
			if r.Type == "" {
				return bad("%q is not a data type. Use a name such as Unsigned 16, Signed 32 or Float 32", get("type"))
			}
		}
		if s := get("characters"); s != "" {
			if r.Chars, err = strconv.Atoi(s); err != nil || r.Chars < 1 || r.Chars > 250 {
				return bad("the number of characters must be between 1 and 250")
			}
		}
		if s := strings.ToUpper(plain(get("byteorder"))); s != "" {
			if r.Order = modbus.Order(s); !r.Order.Valid() {
				return bad("%q is not a byte order. Use ABCD, CDAB, BADC or DCBA", get("byteorder"))
			}
		}
		for k, v := range map[string]*float64{"factor": &r.Scale, "offset": &r.Offset} {
			if s := strings.Replace(get(k), ",", ".", 1); s != "" {
				if *v, err = strconv.ParseFloat(s, 64); err != nil || *v-*v != 0 {
					return bad("the %s %q is not a number", k, get(k))
				}
			}
		}
		p.Registers = append(p.Registers, r)
	}
	if len(p.Registers) == 0 {
		return p, errors.New("this file has no registers")
	}
	return p, nil
}
