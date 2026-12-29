package master

import (
	"context"
	"encoding/hex"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/K0I05/OpenLogic/internal/link"
	"github.com/K0I05/OpenLogic/internal/modbus"
)

// Answer reports a single action, such as a write, to the interface.
type Answer struct {
	Outcome Outcome  `json:"outcome"`
	Message string   `json:"message"`
	Hints   []string `json:"hints"`
	Ms      float64  `json:"ms"`
	Request string   `json:"request"`
	Reply   string   `json:"reply"`
	Lines   []string `json:"lines"`
}

func answer(r Reply, good string) Answer {
	a := Answer{Outcome: r.Outcome, Message: good, Hints: r.Hints, Ms: millis(r.Elapsed),
		Request: modbus.HexString(r.Sent), Reply: modbus.HexString(r.Received)}
	if r.Outcome == Sent {
		a.Message = "Broadcast sent. Devices do not answer broadcasts."
	}
	if r.Err != nil {
		a.Message = r.Err.Error()
	}
	return a
}

// WriteRequest describes values to write.
type WriteRequest struct {
	Unit     int             `json:"unit"`
	FC       byte            `json:"fc"` // 0 picks the function from the number of values
	Address  string          `json:"address"`
	Notation modbus.Notation `json:"notation"`
	Reg32    bool            `json:"reg32"`
	Type     modbus.Type     `json:"type"`
	Chars    int             `json:"chars"`
	Order    modbus.Order    `json:"order"`
	Values   []string        `json:"values"`
	And      string          `json:"and"`
	Or       string          `json:"or"`
}

var errLocked = errors.New("writing is locked. Turn on \"Allow writes\" first")

func (e *Engine) unlocked() bool {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.st.Unlock
}

// BuildWrite turns a write into a PDU.
func BuildWrite(w WriteRequest) ([]byte, error) {
	if !w.Order.Valid() {
		w.Order = modbus.ABCD
	}
	coils := w.FC == 5 || w.FC == 15
	table := byte(modbus.FCReadHolding)
	if coils {
		table = modbus.FCReadCoils
	}
	addr, err := modbus.ParseAddress(w.Address, w.Notation, table)
	if err != nil {
		return nil, err
	}
	switch w.FC {
	case 5, 15:
		var bits []bool
		for i, v := range w.Values {
			b, err := modbus.ParseBit(v)
			if err != nil {
				return nil, fmt.Errorf("value %d: %w", i+1, err)
			}
			bits = append(bits, b)
		}
		return modbus.WriteCoilsPDU(w.FC, addr, bits)
	case 22:
		and, err := modbus.ParseInt(w.And, 16)
		if err != nil {
			return nil, fmt.Errorf("AND mask: %w", err)
		}
		or, err := modbus.ParseInt(w.Or, 16)
		if err != nil {
			return nil, fmt.Errorf("OR mask: %w", err)
		}
		return modbus.MaskWritePDU(addr, uint16(and), uint16(or)), nil
	case 0, 6, 16:
		var data []byte
		for i, v := range w.Values {
			b, err := modbus.EncodeValue(w.Type, v, w.Order, w.Chars)
			if err != nil {
				return nil, fmt.Errorf("value %d: %w", i+1, err)
			}
			data = append(data, b...)
		}
		fc := w.FC
		if fc == 0 {
			fc = 16
			if len(data) == modbus.RegisterBytes(w.Reg32) {
				fc = 6
			}
		}
		return modbus.WriteRegistersPDU(fc, addr, data, w.Reg32)
	}
	return nil, fmt.Errorf("function %d is not a write", w.FC)
}

// Write sends values to a device. Writes are never retried, because the first
// attempt may have worked even when its confirmation was lost.
func (e *Engine) Write(ctx context.Context, w WriteRequest) (Answer, error) {
	if !e.unlocked() {
		return Answer{}, errLocked
	}
	if err := checkUnit(w.Unit, e.Config().Connection.Wide); err != nil {
		return Answer{}, err
	}
	pdu, err := BuildWrite(w)
	if err != nil {
		return Answer{}, err
	}
	r := e.do(ctx, uint16(w.Unit), pdu, 0, func(o *Options) { o.Reg32 = w.Reg32 })
	return answer(r, fmt.Sprintf("Written and confirmed with function %d.", pdu[0])), nil
}

// RawRequest is a hand-made message.
type RawRequest struct {
	Unit int    `json:"unit"`
	Hex  string `json:"hex"` // function code and data, without unit ID and checksum
}

// Raw sends any PDU. Requests that could change the device need the write lock
// to be off.
func (e *Engine) Raw(ctx context.Context, q RawRequest) (Answer, error) {
	pdu, err := hex.DecodeString(strings.NewReplacer(" ", "", ",", "", "0x", "", "\n", "", "-", "").Replace(q.Hex))
	if err != nil || len(pdu) == 0 {
		return Answer{}, errors.New("enter the function code and data as hexadecimal bytes, such as 03 00 00 00 0A")
	}
	if pdu[0] == 0 || pdu[0] > 127 {
		return Answer{}, errors.New("the function code must be between 01 and 7F")
	}
	if err := checkUnit(q.Unit, e.Config().Connection.Wide); err != nil {
		return Answer{}, err
	}
	if !harmless(pdu) && !e.unlocked() {
		return Answer{}, errLocked
	}
	r := e.do(ctx, uint16(q.Unit), pdu, 0, func(o *Options) { o.Flexible = true })
	return answer(r, fmt.Sprintf("Reply received, %d data bytes.", max(0, len(r.PDU)-1))), nil
}

func harmless(pdu []byte) bool {
	switch pdu[0] {
	case 1, 2, 3, 4, 7, 11, 12, 17, 20, 24, 43:
		return true
	case 8:
		return len(pdu) >= 3 && pdu[1] == 0 && pdu[2] == 0 // loopback only
	}
	return false
}

// Identify asks a device what it is, with every function made for that.
func (e *Engine) Identify(ctx context.Context, unit int) (Answer, error) {
	if err := checkUnit(unit, e.Config().Connection.Wide); err != nil {
		return Answer{}, err
	}
	a := Answer{Outcome: OK, Lines: []string{}}
	names := []string{"Vendor", "Product code", "Revision", "Vendor URL", "Product name", "Model", "Application"}
	next, level := byte(0), byte(2)
	found := false
	for i := 0; i < 20; i++ {
		r := e.do(ctx, uint16(unit), []byte{43, 14, level, next}, 0, nil)
		if r.Outcome == IOError {
			return answer(r, ""), nil
		}
		if r.Outcome == Exception && level == 2 {
			level = 1 // only basic identification is mandatory
			continue
		}
		if r.Outcome != OK || len(r.PDU) < 7 || r.PDU[1] != 14 {
			break
		}
		p, n := r.PDU, 7
		for k := 0; k < int(p[6]) && n+2 <= len(p); k++ {
			end := n + 2 + int(p[n+1])
			if end > len(p) {
				break
			}
			label := fmt.Sprintf("Object %d", p[n])
			if int(p[n]) < len(names) {
				label = names[p[n]]
			}
			a.Lines = append(a.Lines, label+": "+printable(p[n+2:end]))
			found, n = true, end
		}
		if p[4] != 0xFF || p[5] <= next {
			break
		}
		next = p[5]
	}
	if r := e.do(ctx, uint16(unit), []byte{17}, 0, nil); r.Outcome == OK && len(r.PDU) > 2 {
		a.Lines = append(a.Lines, "Server ID: "+printable(r.PDU[2:])+" ("+modbus.HexString(r.PDU[2:])+")")
		found = true
	} else if r.Outcome == IOError {
		return answer(r, ""), nil
	}
	a.Message = fmt.Sprintf("Unit %d identified itself.", unit)
	if !found {
		a.Outcome = Exception
		a.Message = fmt.Sprintf("Unit %d does not support identification. Many simple devices do not.", unit)
	}
	return a, nil
}

func printable(b []byte) string {
	return strings.TrimSpace(strings.Map(func(r rune) rune {
		if r >= 32 && r < 127 {
			return r
		}
		return -1
	}, string(b)))
}

// ScanRequest starts one of the three searches.
type ScanRequest struct {
	Kind     string          `json:"kind"` // units, registers, serial
	From     int             `json:"from"`
	To       int             `json:"to"`
	Unit     int             `json:"unit"`
	FC       byte            `json:"fc"`
	Address  string          `json:"address"`
	Notation modbus.Notation `json:"notation"`
	Timeout  int             `json:"timeoutMs"`
	Bauds    []int           `json:"bauds"`
}

// Finding is one search result.
type Finding struct {
	Title  string       `json:"title"`
	Detail string       `json:"detail"`
	Unit   int          `json:"unit"`
	From   int          `json:"from"`
	To     int          `json:"to"`
	Serial *link.Serial `json:"serial,omitempty"`
}

// ScanState is the progress of a search.
type ScanState struct {
	Kind    string    `json:"kind"`
	Running bool      `json:"running"`
	Done    int       `json:"done"`
	Total   int       `json:"total"`
	Message string    `json:"message"`
	Found   []Finding `json:"found"`
}

// LastScan returns the progress of the latest search, or nil.
func (e *Engine) LastScan() *ScanState {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.found
}

// StopScan cancels a running search.
func (e *Engine) StopScan() {
	e.mu.Lock()
	if e.scan != nil {
		e.scan()
	}
	e.mu.Unlock()
}

// StartScan runs a search in the background.
func (e *Engine) StartScan(q ScanRequest) error {
	n := e.Config().Connection
	if !modbus.IsRead(q.FC) {
		q.FC = 3
	}
	q.Timeout = clamp(q.Timeout, 20, 10000)
	if q.From > q.To {
		return errors.New("the start of the range is after its end")
	}
	limit := 65535
	if q.Kind != "registers" {
		if limit = 255; n.Wide {
			limit = 65535
		}
		if n.Mode != modbus.TCP && q.From < 1 {
			return errors.New("start at unit 1; unit 0 is the broadcast address")
		}
	}
	if q.From < 0 || q.To > limit {
		return fmt.Errorf("the range must stay between 0 and %d", limit)
	}
	e.mu.Lock()
	state, busy := e.st.State, e.scan != nil
	e.mu.Unlock()
	if busy {
		return errors.New("a search is already running")
	}
	if q.Kind == "serial" {
		if n.Kind != "serial" {
			return errors.New("this search needs a serial port")
		}
		if state != "disconnected" {
			return errors.New("disconnect first; this search opens the port with different settings")
		}
	} else if state != "connected" {
		return errNotConnected
	}
	var run func(context.Context, *ScanState, func())
	switch q.Kind {
	case "units":
		addr, err := modbus.ParseAddress(q.Address, q.Notation, q.FC)
		if err != nil {
			return err
		}
		run = func(ctx context.Context, s *ScanState, pub func()) { e.scanUnits(ctx, q, addr, s, pub) }
	case "registers":
		if err := checkUnit(q.Unit, n.Wide); err != nil {
			return err
		}
		run = func(ctx context.Context, s *ScanState, pub func()) { e.scanRegisters(ctx, q, s, pub) }
	case "serial":
		if len(q.Bauds) == 0 {
			return errors.New("choose at least one baud rate")
		}
		run = func(ctx context.Context, s *ScanState, pub func()) { e.scanSerial(ctx, q, n, s, pub) }
	default:
		return fmt.Errorf("unknown search %q", q.Kind)
	}
	ctx, cancel := context.WithCancel(e.ctx)
	e.mu.Lock()
	e.scan, e.found = cancel, nil
	e.mu.Unlock()
	go func() {
		s := &ScanState{Kind: q.Kind, Running: true, Found: []Finding{}}
		pub := func() {
			c := *s
			c.Found = append([]Finding{}, s.Found...)
			e.mu.Lock()
			e.found = &c
			e.mu.Unlock()
			e.Hub.Publish("scan", c)
		}
		pub()
		run(ctx, s, pub)
		if ctx.Err() != nil {
			s.Message = "Stopped."
		}
		s.Running = false
		cancel()
		pub()
		e.mu.Lock()
		e.scan = nil
		e.mu.Unlock()
	}()
	return nil
}

func (e *Engine) scanUnits(ctx context.Context, q ScanRequest, addr uint16, s *ScanState, pub func()) {
	s.Total = q.To - q.From + 1
	pdu, err := modbus.ReadPDU(q.FC, addr, 1, false)
	if err != nil {
		s.Message = err.Error()
		return
	}
	for u := q.From; u <= q.To && ctx.Err() == nil; u++ {
		s.Message = fmt.Sprintf("Asking unit %d", u)
		pub()
		r := e.do(ctx, uint16(u), pdu, 0, func(o *Options) { o.Timeout = time.Duration(q.Timeout) * time.Millisecond })
		s.Done++
		f := Finding{Title: fmt.Sprintf("Unit %d", u), Unit: u}
		var ex *modbus.Exception
		switch {
		case r.Outcome == OK:
			f.Detail = fmt.Sprintf("answered in %.0f ms", millis(r.Elapsed))
		case errors.As(r.Err, &ex):
			if ex.Code == 10 || ex.Code == 11 {
				continue // the gateway speaking for a missing device
			}
			f.Detail = fmt.Sprintf("present, but refused the test read (%s)", strings.ToLower(ex.Name()))
		case r.Outcome == Damaged:
			f.Detail = "something answered, but the reply was damaged"
		case r.Outcome == IOError:
			s.Message = "The search stopped: " + r.Err.Error()
			return
		default:
			continue
		}
		s.Found = append(s.Found, f)
	}
	s.Message = fmt.Sprintf("Found %d of %d units.", len(s.Found), s.Total)
}

func (e *Engine) scanRegisters(ctx context.Context, q ScanRequest, s *ScanState, pub func()) {
	s.Total = q.To - q.From + 1
	block := 64
	if modbus.IsBitRead(q.FC) {
		block = 256
	}
	silent := 0
	var fatal error
	good := func(from, to int) {
		if k := len(s.Found) - 1; k >= 0 && s.Found[k].To+1 == from {
			s.Found[k].To = to
		} else {
			s.Found = append(s.Found, Finding{Unit: q.Unit, From: from, To: to})
		}
		f := &s.Found[len(s.Found)-1]
		f.Title = modbus.FormatAddress(f.From, q.Notation, q.FC)
		if f.To > f.From {
			f.Title += " to " + modbus.FormatAddress(f.To, q.Notation, q.FC)
		}
		f.Detail = fmt.Sprintf("%d readable", f.To-f.From+1)
	}
	var probe func(from, to int)
	probe = func(from, to int) {
		if ctx.Err() != nil || fatal != nil {
			return
		}
		pdu, err := modbus.ReadPDU(q.FC, uint16(from), to-from+1, false)
		if err != nil {
			fatal = err
			return
		}
		r := e.do(ctx, uint16(q.Unit), pdu, 1, func(o *Options) { o.Timeout = time.Duration(q.Timeout) * time.Millisecond })
		var ex *modbus.Exception
		switch {
		case r.Outcome == OK:
			silent = 0
			good(from, to)
		case errors.As(r.Err, &ex):
			silent = 0
			if ex.Code == 1 {
				fatal = fmt.Errorf("the device does not support function %d", q.FC)
				return
			}
			if from < to {
				mid := (from + to) / 2
				probe(from, mid)
				probe(mid+1, to)
				return
			}
		case r.Outcome == IOError:
			fatal = r.Err
			return
		default:
			if silent++; silent >= 3 {
				fatal = errors.New("the device stopped answering")
				return
			}
			if from < to { // some devices ignore reads that touch missing registers
				mid := (from + to) / 2
				probe(from, mid)
				probe(mid+1, to)
				return
			}
		}
		s.Done += to - from + 1
		s.Message = "Reading " + modbus.FormatAddress(to, q.Notation, q.FC)
		pub()
	}
	for a := q.From; a <= q.To && ctx.Err() == nil && fatal == nil; a += block {
		probe(a, min(a+block-1, q.To))
	}
	if fatal != nil {
		s.Message = "The search stopped: " + fatal.Error()
		return
	}
	n := 0
	for _, f := range s.Found {
		n += f.To - f.From + 1
	}
	s.Message = fmt.Sprintf("%d of %d addresses can be read.", n, s.Total)
}

func (e *Engine) scanSerial(ctx context.Context, q ScanRequest, n Connection, s *ScanState, pub func()) {
	type format struct {
		data   int
		parity string
		stop   string
	}
	formats := []format{{8, "none", "1"}, {8, "even", "1"}, {8, "odd", "1"}, {8, "none", "2"}}
	if n.Mode == modbus.ASCII {
		formats = []format{{7, "even", "1"}, {7, "odd", "1"}, {7, "none", "2"}, {8, "none", "1"}, {8, "even", "1"}}
	}
	s.Total = len(q.Bauds) * len(formats) * (q.To - q.From + 1)
	pdu, _ := modbus.ReadPDU(q.FC, 0, 1, false)
	o := Options{Mode: n.Mode, Wide: n.Wide, Echo: n.Echo}
	for _, baud := range q.Bauds {
		for _, f := range formats {
			set := n.Serial
			set.Baud, set.DataBits, set.Parity, set.StopBits = baud, f.data, f.parity, f.stop
			c, err := link.OpenSerial(set)
			if err != nil {
				s.Message = err.Error()
				return
			}
			o.Timeout = time.Duration(q.Timeout)*time.Millisecond + 40*set.CharTime()
			for u := q.From; u <= q.To; u++ {
				s.Message = fmt.Sprintf("Trying %s, unit %d", set, u)
				pub()
				r := Transact(ctx, c, 0, uint16(u), pdu, o)
				e.record(r, o)
				s.Done++
				if ctx.Err() != nil || r.Outcome == IOError {
					c.Close()
					if r.Outcome == IOError {
						s.Message = r.Err.Error()
					}
					return
				}
				if r.Outcome == OK || r.Outcome == Exception {
					c.Close()
					s.Found = append(s.Found, Finding{Title: set.String(), Detail: fmt.Sprintf("unit %d answered", u), Unit: u, Serial: &set})
					s.Message = "Found working serial settings."
					return
				}
				sleep(ctx, 5*time.Millisecond)
			}
			c.Close()
		}
	}
	s.Message = "No combination got an answer. Check the wiring and the unit range."
}
