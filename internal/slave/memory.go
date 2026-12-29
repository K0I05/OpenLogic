// Package slave implements the server side of Modbus: a simulated device with
// data blocks, changing signals and deliberate faults.
package slave

import (
	"encoding/binary"
	"errors"
	"fmt"
	"math"
	"math/rand/v2"
	"strconv"
	"strings"
	"time"

	"github.com/K0I05/OpenLogic/internal/modbus"
)

// Signal makes a value change by itself.
type Signal struct {
	Kind   string  `json:"kind"` // "", noise, ramp, sine, random, counter, toggle
	Min    float64 `json:"min"`
	Max    float64 `json:"max"`
	Period float64 `json:"period"` // seconds
	Pct    float64 `json:"pct"`    // noise only
}

// Item is one value in a block.
type Item struct {
	Name   string      `json:"name,omitempty"`
	Type   modbus.Type `json:"type,omitempty"` // empty: the block's type
	Chars  int         `json:"chars,omitempty"`
	Value  string      `json:"value"`
	Signal *Signal     `json:"signal,omitempty"`
}

// Block is a run of values in one of the four tables.
type Block struct {
	ID       string       `json:"id"`
	Name     string       `json:"name"`
	Enabled  bool         `json:"enabled"`
	FC       byte         `json:"fc"` // the read function: 1 to 4
	Address  string       `json:"address"`
	Units    string       `json:"units"` // empty: every unit the slave answers for
	Reg32    bool         `json:"reg32"`
	Order    modbus.Order `json:"order"`
	Type     modbus.Type  `json:"type"`
	Chars    int          `json:"chars,omitempty"`
	ReadOnly bool         `json:"readOnly"`
	Items    []Item       `json:"items"`
}

type span struct {
	off, size int
	t         modbus.Type
}

// memory is a block with its live data. For bit tables data holds one byte
// per bit.
type memory struct {
	Block
	start int
	units unitSet
	data  []byte
	spans []span
	dirty bool
	next  []time.Time // when random signals change
}

func (m *memory) bits() bool { return modbus.IsBitRead(m.FC) }

// width is the number of data bytes per address.
func (m *memory) width() int {
	if m.bits() {
		return 1
	}
	return modbus.RegisterBytes(m.Reg32)
}

func (m *memory) length() int { return len(m.data) / m.width() }

func (m *memory) itemType(i int) (modbus.Type, int) {
	if m.bits() {
		return modbus.Bit, 0
	}
	if t := m.Items[i].Type; t.Size(m.Items[i].Chars) > 0 {
		return t, m.Items[i].Chars
	}
	return m.Type, m.Chars
}

const maxItems = 10000

// build prepares a block for use. Values that do not fit their type become 0.
func build(b Block, n modbus.Notation) (*memory, error) {
	m := &memory{Block: b, dirty: true}
	fail := func(err error) (*memory, error) { return nil, fmt.Errorf("block %q: %w", b.Name, err) }
	if !modbus.IsRead(b.FC) {
		return fail(errors.New("choose a table"))
	}
	if m.bits() {
		m.Reg32 = false
		m.Type = modbus.Bit
	} else if m.Type.Size(m.Chars) == 0 || m.Type == modbus.Event {
		m.Type = modbus.U16
	}
	if b.FC == modbus.FCReadDiscrete || b.FC == modbus.FCReadInput {
		m.ReadOnly = true
	}
	if !m.Order.Valid() {
		m.Order = modbus.ABCD
	}
	a, err := modbus.ParseAddress(b.Address, n, b.FC)
	if err != nil {
		return fail(err)
	}
	m.start = int(a)
	if m.units, err = parseUnits(b.Units); err != nil {
		return fail(err)
	}
	if len(b.Items) > maxItems {
		return fail(fmt.Errorf("a block can hold at most %d values", maxItems))
	}
	m.Items = append([]Item{}, b.Items...)
	m.next = make([]time.Time, len(m.Items))
	for i := range m.Items {
		t, chars := m.itemType(i)
		size := t.Size(chars)
		if t == modbus.Bit {
			size = 1
		}
		m.spans = append(m.spans, span{len(m.data), size, t})
		m.data = append(m.data, make([]byte, size)...)
		if err := m.set(i, m.Items[i].Value); err != nil {
			zero := "0"
			if t == modbus.Text {
				zero = ""
			}
			_ = m.set(i, zero)
		}
	}
	if len(m.data)%m.width() != 0 {
		return fail(errors.New("the values do not fill whole 32-bit registers"))
	}
	if m.start+m.length() > 65536 {
		return fail(errors.New("the block runs past address 65535"))
	}
	return m, nil
}

func (m *memory) put(i int, text string) error {
	s := m.spans[i]
	if s.t == modbus.Bit {
		b, err := modbus.ParseBit(text)
		if err != nil {
			return err
		}
		v := byte(0)
		if b {
			v = 1
		}
		m.dirty = m.dirty || m.data[s.off] != v
		m.data[s.off] = v
		return nil
	}
	b, err := modbus.EncodeValue(s.t, text, m.Order, s.size)
	if err != nil {
		return err
	}
	if string(b) != string(m.data[s.off:s.off+s.size]) {
		copy(m.data[s.off:], b)
		m.dirty = true
	}
	return nil
}

// set changes a value and the base that noise varies around.
func (m *memory) set(i int, text string) error {
	if err := m.put(i, text); err != nil {
		return err
	}
	m.Items[i].Value = m.text(i)
	m.dirty = true
	return nil
}

func (m *memory) text(i int) string {
	s := m.spans[i]
	if s.t == modbus.Bit {
		return strconv.Itoa(int(m.data[s.off]))
	}
	t, _, err := modbus.DecodeValue(s.t, m.data[s.off:s.off+s.size], m.Order)
	if err != nil {
		return err.Error()
	}
	return t
}

// written updates the base values after a master changed bytes from..to.
func (m *memory) written(from, to int) {
	for i, s := range m.spans {
		if s.off < to && s.off+s.size > from {
			m.Items[i].Value = m.text(i)
		}
	}
	m.dirty = true
}

func limits(t modbus.Type) (lo, hi float64) {
	switch t {
	case modbus.U16, modbus.Hex16, modbus.Bin16:
		return 0, 65535
	case modbus.I16:
		return -32768, 32767
	case modbus.BCD16:
		return 0, 9999
	case modbus.U32, modbus.Hex32:
		return 0, math.MaxUint32
	case modbus.I32:
		return math.MinInt32, math.MaxInt32
	case modbus.BCD32:
		return 0, 99999999
	case modbus.U64:
		return 0, 1 << 63
	case modbus.I64:
		return -(1 << 62), 1 << 62
	}
	return -math.MaxFloat32, math.MaxFloat32
}

// tick advances the signals to time t, counted from epoch.
func (m *memory) tick(epoch, now time.Time) {
	el := now.Sub(epoch).Seconds()
	for i := range m.Items {
		g := m.Items[i].Signal
		if g == nil || g.Kind == "" {
			continue
		}
		t := m.spans[i].t
		if t == modbus.Text {
			continue
		}
		p := math.Max(g.Period, 0.1)
		phase := math.Mod(el, p) / p
		if t == modbus.Bit {
			switch g.Kind {
			case "random":
				if now.Before(m.next[i]) {
					continue
				}
				m.next[i] = now.Add(time.Duration(p * float64(time.Second)))
				_ = m.put(i, strconv.Itoa(rand.IntN(2)))
			default: // on for half of each period
				v := "0"
				if phase < 0.5 {
					v = "1"
				}
				_ = m.put(i, v)
			}
			continue
		}
		var v float64
		switch g.Kind {
		case "noise":
			b, err := strconv.ParseFloat(m.Items[i].Value, 64)
			if err != nil {
				continue
			}
			v = b * (1 + (rand.Float64()*2-1)*g.Pct/100)
		case "ramp":
			v = g.Min + (g.Max-g.Min)*phase
		case "sine":
			v = (g.Min+g.Max)/2 + (g.Max-g.Min)/2*math.Sin(2*math.Pi*phase)
		case "random":
			if now.Before(m.next[i]) {
				continue
			}
			m.next[i] = now.Add(time.Duration(p * float64(time.Second)))
			v = g.Min + (g.Max-g.Min)*rand.Float64()
		case "counter": // one step each period, wrapping from max to min
			steps := math.Floor(el / p)
			if n := math.Floor(g.Max-g.Min) + 1; n > 0 {
				v = g.Min + math.Mod(steps, n)
			}
		case "toggle":
			v = g.Min
			if phase < 0.5 {
				v = g.Max
			}
		default:
			continue
		}
		lo, hi := limits(t)
		v = math.Max(lo, math.Min(hi, v))
		if t == modbus.F32 || t == modbus.F64 {
			_ = m.put(i, strconv.FormatFloat(v, 'g', 7, 64))
			continue
		}
		n := strconv.FormatFloat(math.Round(v), 'f', 0, 64)
		if t == modbus.Hex16 || t == modbus.Hex32 {
			n = strconv.FormatInt(int64(v), 16)
		} else if t == modbus.Bin16 {
			n = strconv.FormatInt(int64(v), 2)
		}
		_ = m.put(i, n)
	}
}

// unitSet is a parsed list such as "1, 5-10" or "all".
type unitSet struct {
	all    bool
	ranges [][2]int
}

func (u unitSet) has(v int) bool {
	if u.all {
		return true
	}
	for _, r := range u.ranges {
		if v >= r[0] && v <= r[1] {
			return true
		}
	}
	return false
}

func parseUnits(s string) (unitSet, error) {
	s = strings.ToLower(strings.TrimSpace(s))
	if s == "" || s == "all" || s == "*" {
		return unitSet{all: true}, nil
	}
	var u unitSet
	for _, p := range strings.FieldsFunc(s, func(r rune) bool { return r == ',' || r == ' ' || r == ';' }) {
		a, b, isRange := strings.Cut(p, "-")
		lo, err := strconv.Atoi(a)
		hi := lo
		if err == nil && isRange {
			hi, err = strconv.Atoi(b)
		}
		if err != nil || lo < 0 || hi > 65535 || lo > hi {
			return u, fmt.Errorf("%q is not a unit ID or a range such as 1-10", p)
		}
		u.ranges = append(u.ranges, [2]int{lo, hi})
	}
	return u, nil
}

// Identity is what the slave says about itself.
type Identity struct {
	Vendor   string `json:"vendor"`
	Product  string `json:"product"`
	Revision string `json:"revision"`
}

// device answers PDUs from its memory. It is not safe for concurrent use.
type device struct {
	units  unitSet
	blocks []*memory
	id     Identity
}

func (d *device) find(fc byte, unit, addr int) (*memory, int) {
	for _, m := range d.blocks {
		if m.Enabled && m.FC == fc && addr >= m.start && addr < m.start+m.length() && m.units.has(unit) {
			return m, addr - m.start
		}
	}
	return nil, 0
}

type exception byte

func (d *device) read(fc byte, unit, addr, count int) ([]byte, exception) {
	limit := 125
	if modbus.IsBitRead(fc) {
		limit = 2000
	}
	if count < 1 || count > limit {
		return nil, 3
	}
	var out []byte
	var bits []bool
	width := 0
	for i := 0; i < count; i++ {
		m, k := d.find(fc, unit, addr+i)
		if m == nil || (width != 0 && width != m.width()) {
			return nil, 2
		}
		width = m.width()
		if m.bits() {
			bits = append(bits, m.data[k] == 1)
		} else {
			out = append(out, m.data[k*width:(k+1)*width]...)
		}
	}
	if bits != nil {
		out = modbus.PackBits(bits)
	}
	if len(out) > 250 {
		return nil, 3
	}
	return append([]byte{fc, byte(len(out))}, out...), 0
}

// write stores count addresses. data holds one byte per bit for coils. It
// changes nothing unless every address can be written.
func (d *device) write(fc byte, unit, addr, count int, data []byte) exception {
	type target struct {
		m *memory
		k int
	}
	ts := make([]target, count)
	for i := range ts {
		m, k := d.find(fc, unit, addr+i)
		if m == nil || m.ReadOnly {
			return 2
		}
		if len(data) != count*m.width() {
			return 3
		}
		ts[i] = target{m, k}
	}
	for i, t := range ts {
		w := t.m.width()
		copy(t.m.data[t.k*w:], data[i*w:(i+1)*w])
	}
	for i := 0; i < count; {
		m, k, n := ts[i].m, ts[i].k, 0
		for i < count && ts[i].m == m {
			i, n = i+1, n+1
		}
		m.written(k*m.width(), (k+n)*m.width())
	}
	return 0
}

// broadcast carries out a write for every unit at once.
func (d *device) broadcast(p []byte) []byte {
	if !modbus.IsWrite(p[0]) || p[0] == modbus.FCReadWrite {
		return []byte{p[0] | 0x80, 1}
	}
	resp := []byte{p[0] | 0x80, 2}
	for _, m := range d.blocks {
		one := device{blocks: []*memory{m}}
		u := 0
		if !m.units.all && len(m.units.ranges) > 0 {
			u = m.units.ranges[0][0]
		}
		if r := one.handle(u, p); r[0]&0x80 == 0 {
			resp = r
		}
	}
	return resp
}

func (d *device) handle(unit int, p []byte) []byte {
	resp, ex := d.answer(unit, p)
	if ex != 0 {
		return []byte{p[0] | 0x80, byte(ex)}
	}
	return resp
}

func (d *device) answer(unit int, p []byte) ([]byte, exception) {
	be := binary.BigEndian
	at := func(i int) int { return int(be.Uint16(p[i:])) }
	fc := p[0]
	switch fc {
	case 1, 2, 3, 4:
		if len(p) != 5 {
			return nil, 3
		}
		return d.read(fc, unit, at(1), at(3))
	case 5:
		if len(p) != 5 || (at(3) != 0 && at(3) != 0xFF00) {
			return nil, 3
		}
		return p, d.write(1, unit, at(1), 1, []byte{p[3] & 1})
	case 6:
		if len(p) != 5 && len(p) != 7 {
			return nil, 3
		}
		return p, d.write(3, unit, at(1), 1, p[3:])
	case 7:
		return []byte{7, 0}, 0
	case 8:
		if len(p) < 3 {
			return nil, 3
		}
		if at(1) != 0 {
			return nil, 1
		}
		return p, 0
	case 15:
		if len(p) < 6 || at(3) < 1 || at(3) > 1968 || int(p[5]) != (at(3)+7)/8 || len(p) != 6+int(p[5]) {
			return nil, 3
		}
		data := make([]byte, at(3))
		for i, b := range modbus.UnpackBits(p[6:], at(3)) {
			if b {
				data[i] = 1
			}
		}
		return p[:5], d.write(1, unit, at(1), at(3), data)
	case 16:
		if len(p) < 6 || at(3) < 1 || at(3) > 123 || len(p) != 6+int(p[5]) {
			return nil, 3
		}
		return p[:5], d.write(3, unit, at(1), at(3), p[6:])
	case 17:
		return append(append([]byte{17, byte(len(d.id.Product) + 1)}, d.id.Product...), 0xFF), 0
	case 22:
		if len(p) != 7 {
			return nil, 3
		}
		m, k := d.find(3, unit, at(1))
		if m == nil || m.width() != 2 {
			return nil, 2
		}
		v := be.Uint16(m.data[k*2:])
		and, or := be.Uint16(p[3:]), be.Uint16(p[5:])
		return p, d.write(3, unit, at(1), 1, be.AppendUint16(nil, v&and|or&^and))
	case 23:
		if len(p) < 10 || len(p) != 10+int(p[9]) || at(7) < 1 || at(7) > 121 {
			return nil, 3
		}
		if _, ex := d.read(3, unit, at(1), at(3)); ex != 0 {
			return nil, ex
		}
		if ex := d.write(3, unit, at(5), at(7), p[10:]); ex != 0 {
			return nil, ex
		}
		r, ex := d.read(3, unit, at(1), at(3)) // the specification writes first
		if ex == 0 {
			r[0] = 23
		}
		return r, ex
	case 43:
		if len(p) != 4 || p[1] != 14 {
			return nil, 1
		}
		if p[2] < 1 || p[2] > 4 {
			return nil, 3
		}
		objects := []string{d.id.Vendor, d.id.Product, d.id.Revision}
		first := int(p[3])
		if p[2] == 4 {
			if first >= len(objects) {
				return nil, 2
			}
			objects = objects[:first+1]
		} else if first >= len(objects) {
			first = 0
		}
		out := []byte{43, 14, p[2], 0x81, 0, 0, byte(len(objects) - first)}
		for i := first; i < len(objects); i++ {
			out = append(append(out, byte(i), byte(len(objects[i]))), objects[i]...)
		}
		return out, 0
	}
	return nil, 1
}
