package master

import (
	"context"
	"errors"
	"fmt"
	"math"
	"slices"
	"strconv"
	"time"

	"github.com/K0I05/OpenLogic/internal/modbus"
)

// ListKind marks a poll that reads its own registers instead of one range.
const ListKind = "list"

// Register is one labelled value of a register list.
type Register struct {
	ID      string       `json:"id"`
	Label   string       `json:"label"`
	FC      byte         `json:"fc"`
	Address string       `json:"address"`
	Type    modbus.Type  `json:"type"`
	Chars   int          `json:"chars,omitempty"`
	Order   modbus.Order `json:"order,omitempty"`
	Scale   float64      `json:"scale,omitempty"`
	Offset  float64      `json:"offset,omitempty"`
	Unit    string       `json:"unit,omitempty"`
}

// place is where a register sits in the device.
type place struct {
	unit  int
	fc    byte
	addr  uint16
	count int // coils or registers
	reg32 bool
}

// reading is the last answer for one register.
type reading struct {
	at   place
	data []byte // wire bytes, or one byte per coil
	err  string
}

func (p *Poll) checkList() error {
	seen := map[string]bool{}
	for i := range p.Registers {
		r := &p.Registers[i]
		if r.ID == "" || seen[r.ID] {
			return errors.New("every register needs its own ID")
		}
		seen[r.ID] = true
		if !modbus.IsRead(r.FC) {
			return fmt.Errorf("register %q uses function %d, which is not a read", r.Label, r.FC)
		}
		if !r.Order.Valid() {
			r.Order = modbus.ABCD
		}
		if modbus.IsBitRead(r.FC) {
			r.Type = modbus.Bit
		} else if r.Type.Size(r.Chars) == 0 {
			r.Type = modbus.U16
		}
	}
	return nil
}

func (p Poll) place(r Register, n modbus.Notation) (place, error) {
	at := place{unit: p.Unit, fc: r.FC, count: 1}
	addr, err := modbus.ParseAddress(r.Address, n, r.FC)
	if err != nil {
		return at, err
	}
	at.addr = addr
	if !modbus.IsBitRead(r.FC) {
		at.reg32 = p.Reg32
		size, rb := r.Type.Size(r.Chars), modbus.RegisterBytes(p.Reg32)
		if size%rb != 0 {
			return at, errors.New("choose a 32-bit or 64-bit type")
		}
		at.count = size / rb
	}
	_, err = modbus.ReadPDU(at.fc, at.addr, at.count, at.reg32)
	return at, err
}

// span is one request that covers neighbouring registers.
type span struct {
	place
	ids []string
}

// spans joins registers that touch or overlap into shared requests. It never
// reads across a gap, because devices refuse ranges with missing addresses.
func spans(ids []string, at map[string]place) []span {
	byTable := map[byte][]string{}
	for _, id := range ids {
		byTable[at[id].fc] = append(byTable[at[id].fc], id)
	}
	var out []span
	for fc := byte(1); fc <= 4; fc++ {
		list := byTable[fc]
		slices.SortStableFunc(list, func(a, b string) int { return int(at[a].addr) - int(at[b].addr) })
		first := len(out)
		for _, id := range list {
			q := at[id]
			if len(out) > first {
				s := &out[len(out)-1]
				end := max(int(s.addr)+s.count, int(q.addr)+q.count)
				if int(q.addr) <= int(s.addr)+s.count && end-int(s.addr) <= modbus.MaxCount(fc, q.reg32) {
					s.count = end - int(s.addr)
					s.ids = append(s.ids, id)
					continue
				}
			}
			out = append(out, span{q, []string{id}})
		}
	}
	return out
}

// cut takes the bytes of one register out of the reply to a span.
func (s span) cut(q place, pdu []byte) []byte {
	data, off := pdu[2:], int(q.addr)-int(s.addr)
	if modbus.IsBitRead(s.fc) {
		if bits := modbus.UnpackBits(data, min(s.count, len(data)*8)); off < len(bits) && bits[off] {
			return []byte{1}
		}
		return []byte{0}
	}
	rb := modbus.RegisterBytes(s.reg32)
	return data[off*rb : (off+q.count)*rb]
}

// shortReason fits in the value column.
func shortReason(r Reply) string {
	var ex *modbus.Exception
	switch {
	case errors.As(r.Err, &ex):
		return fmt.Sprintf("refused, code %d", ex.Code)
	case r.Outcome == Timeout:
		return "no reply"
	case r.Outcome == Damaged:
		return "damaged reply"
	}
	return "not read"
}

// runList reads every register of a list with as few requests as possible.
func (e *Engine) runList(ctx context.Context, p Poll, n modbus.Notation, retries int, wide bool) (Result, error) {
	got := map[string]reading{}
	at := map[string]place{}
	labels := map[string]string{}
	started := time.Now()
	var ids []string
	var replies []Reply
	var bad *Reply // the first failure
	where := ""
	fail := func(id string, r Reply, short string) {
		got[id] = reading{at: at[id], err: short}
		if bad == nil {
			bad, where = &r, labels[id]
		}
	}
	unitErr := checkUnit(p.Unit, wide)
	if unitErr == nil && len(p.Registers) == 0 {
		unitErr = errors.New("this list has no registers yet")
	}
	if unitErr != nil {
		bad = &Reply{Outcome: Mismatch, Err: unitErr}
	} else {
		for _, r := range p.Registers {
			labels[r.ID] = r.Label
			if r.Label == "" {
				labels[r.ID] = r.Address
			}
			q, err := p.place(r, n)
			at[r.ID] = q
			if err != nil {
				fail(r.ID, Reply{Outcome: Mismatch, Err: err}, err.Error())
				continue
			}
			ids = append(ids, r.ID)
		}
	}
	silent, good := 0, 0
	todo := spans(ids, at)
	for i := 0; i < len(todo); i++ {
		s := todo[i]
		pdu, err := modbus.ReadPDU(s.fc, s.addr, s.count, s.reg32)
		if err != nil { // place has checked this already
			return Result{}, err
		}
		r := e.do(ctx, uint16(p.Unit), pdu, retries, func(o *Options) { o.Reg32 = s.reg32 })
		if len(r.Sent) > 0 {
			replies = append(replies, r)
		}
		if r.Outcome == OK {
			good++
			for _, id := range s.ids {
				got[id] = reading{at: at[id], data: s.cut(at[id], r.PDU)}
			}
			continue
		}
		var ex *modbus.Exception
		if len(s.ids) > 1 && errors.As(r.Err, &ex) && (ex.Code == 2 || ex.Code == 3) {
			// One missing register must not hide its neighbours.
			for _, id := range s.ids {
				todo = append(todo, span{at[id], []string{id}})
			}
			continue
		}
		broadcast := r.Outcome == Sent
		if broadcast {
			r.Outcome, r.Err = Mismatch, errors.New("unit 0 is the broadcast address, which devices never answer")
		}
		if r.Outcome == Timeout {
			silent++
		}
		stop := r.Outcome == IOError || r.Outcome == Cancelled || broadcast || silent >= 2 && good == 0
		for _, id := range s.ids {
			fail(id, r, shortReason(r))
		}
		if stop {
			for _, rest := range todo[i+1:] {
				for _, id := range rest.ids {
					fail(id, r, "not read")
				}
			}
			break
		}
	}

	e.mu.Lock()
	exists := false
	for _, q := range e.cfg.Polls {
		if q.ID == p.ID && q.Kind == ListKind { // decode with the newest settings
			p, exists = q, true
		}
	}
	if !exists {
		e.mu.Unlock()
		return Result{ID: p.ID}, nil
	}
	res := e.results[p.ID]
	if res == nil {
		res = &Result{ID: p.ID}
		e.results[p.ID] = res
	}
	res.Ms = 0
	for _, r := range replies {
		res.Stats.add(r)
		res.Ms += millis(r.Elapsed)
	}
	res.Outcome, res.Message, res.Hints, res.Time = OK, "", nil, started
	if bad != nil {
		res.Outcome, res.Hints, res.Message = bad.Outcome, bad.Hints, bad.Err.Error()
		if good > 0 || bad.Outcome == Mismatch && unitErr == nil {
			missing := 0
			for _, g := range got {
				if g.err != "" {
					missing++
				}
			}
			res.Message = fmt.Sprintf("%d of %d registers could not be read. %s: %s", missing, len(got), where, bad.Err)
		}
	}
	if good > 0 {
		res.RowsTime = started
	}
	res.got = got
	res.Rows = listRows(p, e.cfg.Notation, got)
	out := *res
	e.mu.Unlock()
	e.logRow(p, out)
	e.Hub.Publish("result:"+p.ID, out)
	return out, nil
}

// listRows shows readings with the labels, types and scaling of the list.
func listRows(p Poll, n modbus.Notation, got map[string]reading) []Row {
	rows := []Row{}
	for _, r := range p.Registers {
		row := Row{Key: r.ID, Address: r.Address, Name: r.Label, Type: string(r.Type), Unit: r.Unit}
		at, err := p.place(r, n)
		g, ok := got[r.ID]
		switch {
		case err != nil:
			row.Error = err.Error()
		case !ok || g.at != at: // changed since the last read
			row.Proto = int(at.addr)
		case g.err != "":
			row.Proto, row.Error = int(at.addr), g.err
		case modbus.IsBitRead(r.FC):
			v := float64(g.data[0])
			row.Proto, row.Value, row.Num = int(at.addr), strconv.Itoa(int(g.data[0])), &v
		default:
			row.Proto, row.Hex = int(at.addr), modbus.HexString(g.data)
			row.decode(r.Type, g.data, r.Order, r.Scale, r.Offset)
		}
		rows = append(rows, row)
	}
	return rows
}

// decode fills in the value of a register, with its scaling.
func (row *Row) decode(t modbus.Type, b []byte, o modbus.Order, scale, offset float64) {
	text, num, err := modbus.DecodeValue(t, b, o)
	if err != nil {
		row.Error = err.Error()
	} else if t.Numeric() {
		if scale != 0 && scale != 1 || offset != 0 {
			if scale == 0 {
				scale = 1
			}
			num = num*scale + offset
			text = strconv.FormatFloat(num, 'g', 10, 64)
		}
		if !math.IsNaN(num) && !math.IsInf(num, 0) {
			row.Num = &num
		}
	}
	row.Value = text
}
