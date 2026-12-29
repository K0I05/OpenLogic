package master

import (
	"context"
	"encoding/binary"
	"encoding/csv"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/K0I05/OpenLogic/internal/link"
	"github.com/K0I05/OpenLogic/internal/modbus"
	"github.com/K0I05/OpenLogic/internal/traffic"
	"github.com/K0I05/OpenLogic/internal/ui"
)

// Connection says how to reach the devices.
type Connection struct {
	Kind      string      `json:"kind"` // tcp or serial
	Mode      modbus.Mode `json:"mode"`
	Host      string      `json:"host"`
	Port      int         `json:"port"`
	Serial    link.Serial `json:"serial"`
	TimeoutMs int         `json:"timeoutMs"`
	Retries   int         `json:"retries"`
	GapMs     int         `json:"gapMs"` // pause between requests
	Wide      bool        `json:"wide"`
	Echo      bool        `json:"echo"`
	Reconnect bool        `json:"reconnect"`
}

// Field overrides how the value at one register is shown.
type Field struct {
	Name   string      `json:"name,omitempty"`
	Type   modbus.Type `json:"type,omitempty"`
	Chars  int         `json:"chars,omitempty"`
	Scale  float64     `json:"scale,omitempty"`
	Offset float64     `json:"offset,omitempty"`
	Unit   string      `json:"unit,omitempty"`
}

// Poll is one read that can be sent once or repeatedly. A register list is a
// poll of kind ListKind: it reads Registers, and Address, Count, FC, Order, Type
// and Fields do not apply.
type Poll struct {
	ID         string           `json:"id"`
	Kind       string           `json:"kind,omitempty"`
	Name       string           `json:"name"`
	Unit       int              `json:"unit"`
	FC         byte             `json:"fc"`
	Address    string           `json:"address"`
	Count      int              `json:"count"`
	Reg32      bool             `json:"reg32"`
	Order      modbus.Order     `json:"order"`
	Type       modbus.Type      `json:"type"`
	Chars      int              `json:"chars,omitempty"`
	IntervalMs int              `json:"intervalMs"`
	Enabled    bool             `json:"enabled"`
	Fields     map[string]Field `json:"fields,omitempty"` // key: offset in 16-bit units, or bits
	Registers  []Register       `json:"registers,omitempty"`
}

// Config is everything a session stores.
type Config struct {
	Version    int             `json:"version"`
	App        string          `json:"app"`
	Connection Connection      `json:"connection"`
	Notation   modbus.Notation `json:"notation"`
	Polls      []Poll          `json:"polls"`
}

// Row is one decoded value.
type Row struct {
	Key     string   `json:"key"`
	Address string   `json:"address"`
	Proto   int      `json:"proto"`
	Name    string   `json:"name"`
	Type    string   `json:"type"`
	Hex     string   `json:"hex"`
	Value   string   `json:"value"`
	Num     *float64 `json:"num"`
	Unit    string   `json:"unit"`
	Error   string   `json:"error,omitempty"`
}

// Result is the last answer to a poll, with its statistics.
type Result struct {
	ID       string             `json:"id"`
	Outcome  Outcome            `json:"outcome"`
	Message  string             `json:"message"`
	Hints    []string           `json:"hints"`
	Time     time.Time          `json:"time"`
	Ms       float64            `json:"ms"`
	Rows     []Row              `json:"rows"`
	RowsTime time.Time          `json:"rowsTime"`
	Stats    Stats              `json:"stats"`
	pdu      []byte             // last reply of a range
	got      map[string]reading // last replies of a register list
}

// Stats summarises the replies to one poll.
type Stats struct {
	Sent       int     `json:"sent"`
	OK         int     `json:"ok"`
	Exceptions int     `json:"exceptions"`
	Timeouts   int     `json:"timeouts"`
	Errors     int     `json:"errors"`
	MinMs      float64 `json:"minMs"`
	AvgMs      float64 `json:"avgMs"`
	MaxMs      float64 `json:"maxMs"`
	sum        float64
}

func (s *Stats) add(r Reply) {
	if r.Outcome == Cancelled {
		return
	}
	s.Sent++
	switch r.Outcome {
	case OK:
		s.OK++
	case Exception:
		s.Exceptions++
	case Timeout:
		s.Timeouts++
	default:
		s.Errors++
	}
	if r.Outcome == OK {
		ms := millis(r.Elapsed)
		s.sum += ms
		s.AvgMs = s.sum / float64(s.OK)
		if s.OK == 1 || ms < s.MinMs {
			s.MinMs = ms
		}
		s.MaxMs = math.Max(s.MaxMs, ms)
	}
}

func millis(d time.Duration) float64 { return float64(d.Microseconds()) / 1000 }

// Status is the connection state shown in the interface.
type Status struct {
	State   string `json:"state"` // disconnected, connecting, connected
	Message string `json:"message"`
	Polling bool   `json:"polling"`
	Unlock  bool   `json:"unlock"` // writing is allowed
	LogDir  string `json:"logDir"` // set while values are being logged
}

// Engine owns the connection and runs the polls.
type Engine struct {
	Hub *ui.Hub
	Log *traffic.Log

	bus   sync.Mutex // held for one transaction, guards conn, tx and lastEnd
	conn  link.Conn
	tx    uint16
	ended time.Time

	mu      sync.Mutex // guards everything below
	cfg     Config
	st      Status
	results map[string]*Result
	due     map[string]time.Time
	want    bool // the user wants to be connected
	dialing context.CancelFunc
	scan    context.CancelFunc
	found   *ScanState
	busy    context.CancelFunc // aborts the transaction in progress
	logs    map[string]*valueLog
	wake    chan struct{}
	ctx     context.Context
	cancel  context.CancelFunc
}

// New creates an engine with cfg as its starting configuration.
func New(cfg Config) *Engine {
	ctx, cancel := context.WithCancel(context.Background())
	e := &Engine{Hub: ui.NewHub(), cfg: cfg, results: map[string]*Result{}, due: map[string]time.Time{},
		wake: make(chan struct{}, 1), ctx: ctx, cancel: cancel}
	e.Log = traffic.New(20000, e.Hub.Traffic)
	e.st.State = "disconnected"
	go e.pollLoop()
	return e
}

// Close stops polling and releases the port.
func (e *Engine) Close() {
	e.StopLog()
	e.cancel()
	e.Disconnect()
}

func (e *Engine) nudge() {
	select {
	case e.wake <- struct{}{}:
	default:
	}
}

func (e *Engine) setStatus(f func(*Status)) {
	e.mu.Lock()
	f(&e.st)
	st := e.st
	e.mu.Unlock()
	e.Hub.Publish("status", st)
}

// Config returns a copy of the configuration.
func (e *Engine) Config() Config {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.cfg
}

// SetConfig replaces the configuration and re-reads the last replies with the
// new data types, without contacting the device.
func (e *Engine) SetConfig(c Config) error {
	if err := c.check(); err != nil {
		return err
	}
	e.mu.Lock()
	old := map[string]Poll{}
	for _, p := range e.cfg.Polls {
		old[p.ID] = p
	}
	e.cfg = c
	keep := map[string]bool{}
	var changed []Result
	for _, p := range c.Polls {
		keep[p.ID] = true
		r := e.results[p.ID]
		if r == nil {
			continue
		}
		o := old[p.ID]
		if p.Kind == ListKind {
			r.Rows = listRows(p, c.Notation, r.got)
		} else if o.Unit != p.Unit || o.FC != p.FC || o.Address != p.Address || o.Count != p.Count || o.Reg32 != p.Reg32 {
			r.pdu, r.Rows = nil, nil // the old data belongs to other registers
		} else if r.pdu != nil {
			r.Rows = decodeRows(p, c.Notation, r.pdu)
		}
		changed = append(changed, *r)
	}
	for id := range e.results {
		if !keep[id] {
			delete(e.results, id)
			delete(e.due, id)
		}
	}
	e.mu.Unlock()
	for _, r := range changed {
		e.Hub.Publish("result:"+r.ID, r)
	}
	e.nudge()
	return nil
}

func (c *Config) check() error {
	n := &c.Connection
	if !n.Mode.Valid() {
		return fmt.Errorf("unknown framing %q", n.Mode)
	}
	if n.Kind == "serial" && n.Mode == modbus.TCP {
		return errors.New("a serial port needs RTU or ASCII framing")
	}
	n.TimeoutMs = clamp(n.TimeoutMs, 10, 60000)
	n.Retries = clamp(n.Retries, 0, 10)
	n.GapMs = clamp(n.GapMs, 0, 60000)
	if n.Mode == modbus.TCP {
		n.Wide = false
	}
	if c.Notation == "" {
		c.Notation = modbus.Zero
	}
	seen := map[string]bool{}
	for i := range c.Polls {
		p := &c.Polls[i]
		if p.ID == "" || seen[p.ID] {
			return errors.New("every poll needs its own ID")
		}
		seen[p.ID] = true
		if p.Kind == ListKind {
			if err := p.checkList(); err != nil {
				return err
			}
			p.FC = modbus.FCReadHolding
		}
		if !modbus.IsRead(p.FC) {
			return fmt.Errorf("poll %q uses function %d, which is not a read", p.Name, p.FC)
		}
		if !p.Order.Valid() {
			p.Order = modbus.ABCD
		}
		if modbus.IsBitRead(p.FC) {
			p.Type, p.Reg32 = modbus.Bit, false
		} else if p.Type.Size(p.Chars) == 0 {
			p.Type = modbus.U16
		}
		p.IntervalMs = clamp(p.IntervalMs, 0, 86400000)
	}
	c.Version = 1
	return nil
}

func clamp(v, lo, hi int) int { return max(lo, min(v, hi)) }

// LoadJSON restores a saved configuration.
func (e *Engine) LoadJSON(b []byte) error {
	var c Config
	if err := json.Unmarshal(b, &c); err != nil {
		return errors.New("this is not a valid configuration file")
	}
	cur := e.Config()
	if c.App != cur.App {
		return fmt.Errorf("this file belongs to %q, not to this program", c.App)
	}
	e.mu.Lock()
	for id := range e.results {
		delete(e.results, id)
	}
	e.mu.Unlock()
	return e.SetConfig(c)
}

// Connect opens the connection, and keeps trying when Reconnect is set.
func (e *Engine) Connect() {
	e.mu.Lock()
	if e.want {
		e.mu.Unlock()
		return
	}
	e.want = true
	ctx, cancel := context.WithCancel(e.ctx)
	e.dialing = cancel
	e.mu.Unlock()
	go e.dial(ctx)
}

func (e *Engine) open(n Connection) (link.Conn, string, error) {
	if n.Kind == "serial" {
		c, err := link.OpenSerial(n.Serial)
		return c, n.Serial.String(), err
	}
	c, err := link.Dial(n.Host, n.Port, time.Duration(max(n.TimeoutMs, 3000))*time.Millisecond)
	return c, fmt.Sprintf("%s:%d", n.Host, n.Port), err
}

func (e *Engine) dial(ctx context.Context) {
	for try := 1; ; try++ {
		n := e.Config().Connection
		e.setStatus(func(s *Status) {
			s.State = "connecting"
			if try == 1 {
				s.Message = "Connecting"
			}
		})
		c, name, err := e.open(n)
		if ctx.Err() != nil {
			if err == nil {
				c.Close()
			}
			return
		}
		if err == nil {
			e.bus.Lock()
			e.conn = c
			e.bus.Unlock()
			e.note("Connected to "+name, false)
			e.setStatus(func(s *Status) { s.State, s.Message = "connected", name })
			e.nudge()
			return
		}
		e.note(err.Error(), true)
		if !n.Reconnect {
			e.mu.Lock()
			e.want = false
			e.mu.Unlock()
			e.setStatus(func(s *Status) { s.State, s.Message = "disconnected", err.Error() })
			return
		}
		e.setStatus(func(s *Status) { s.Message = fmt.Sprintf("%s (attempt %d)", err, try) })
		sleep(ctx, 3*time.Second)
		if ctx.Err() != nil {
			return
		}
	}
}

// Disconnect closes the connection and stops trying.
func (e *Engine) Disconnect() {
	e.mu.Lock()
	was := e.want
	e.want = false
	if e.dialing != nil {
		e.dialing()
	}
	if e.scan != nil {
		e.scan()
	}
	if e.busy != nil {
		e.busy()
	}
	e.mu.Unlock()
	e.bus.Lock()
	if e.conn != nil {
		e.conn.Close()
		e.conn = nil
	}
	e.bus.Unlock()
	if was {
		e.note("Disconnected", false)
	}
	e.setStatus(func(s *Status) { s.State, s.Message = "disconnected", "" })
}

// lost handles a connection that failed by itself. The caller holds bus.
func (e *Engine) lost(err error) {
	if e.conn == nil {
		return
	}
	e.conn.Close()
	e.conn = nil
	e.note("Connection lost: "+err.Error(), true)
	e.mu.Lock()
	again := e.want && e.cfg.Connection.Reconnect
	ctx, cancel := context.WithCancel(e.ctx)
	if again {
		e.dialing = cancel
	} else {
		e.want = false
		cancel()
	}
	e.mu.Unlock()
	if again {
		go e.dial(ctx)
		return
	}
	e.setStatus(func(s *Status) { s.State, s.Message = "disconnected", err.Error() })
}

func (e *Engine) note(text string, bad bool) {
	e.Log.Add(traffic.Entry{Dir: "note", Note: text, Bad: bad})
}

var errNotConnected = errors.New("connect to a device first")

// do runs one request with retries and logs the traffic.
func (e *Engine) do(ctx context.Context, unit uint16, pdu []byte, retries int, tune func(*Options)) Reply {
	n := e.Config().Connection
	o := Options{Mode: n.Mode, Timeout: time.Duration(n.TimeoutMs) * time.Millisecond, Wide: n.Wide, Echo: n.Echo}
	if tune != nil {
		tune(&o)
	}
	var r Reply
	for try := 0; try <= retries; try++ {
		r = e.once(ctx, n, unit, pdu, o)
		if r.Outcome != Timeout && r.Outcome != Damaged {
			break
		}
	}
	return r
}

func (e *Engine) once(ctx context.Context, n Connection, unit uint16, pdu []byte, o Options) Reply {
	e.bus.Lock()
	defer e.bus.Unlock()
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	e.mu.Lock()
	e.busy = cancel
	open := e.want
	e.mu.Unlock()
	if e.conn == nil || !open {
		return Reply{Outcome: IOError, Err: errNotConnected, Started: time.Now()}
	}
	gap := time.Duration(n.GapMs) * time.Millisecond
	if n.Kind == "serial" && n.Mode == modbus.RTU {
		// 3.5 characters of silence, or 1.75 ms above 19200 baud.
		gap = max(gap, n.Serial.CharTime()*7/2, 1750*time.Microsecond)
	}
	if wait := gap - time.Since(e.ended); wait > 0 {
		sleep(ctx, wait)
	}
	if ctx.Err() != nil {
		return Reply{Outcome: Cancelled, Err: errors.New("cancelled"), Started: time.Now()}
	}
	e.tx++
	r := Transact(ctx, e.conn, e.tx, unit, pdu, o)
	e.ended = time.Now()
	e.record(r, o)
	if r.Outcome == IOError {
		e.lost(r.Err)
	}
	return r
}

func (e *Engine) record(r Reply, o Options) {
	base := traffic.Entry{Mode: o.Mode, Wide: o.Wide}
	if len(r.Sent) > 0 {
		s := base
		s.Dir, s.Raw, s.Time = "tx", r.Sent, r.Started
		e.Log.Add(s)
	}
	if len(r.Received) > 0 {
		s := base
		s.Dir, s.Raw, s.Response, s.Time = "rx", r.Received, true, r.Started.Add(r.Elapsed)
		s.Note = fmt.Sprintf("%.1f ms", millis(r.Elapsed))
		if r.Err != nil {
			s.Note, s.Bad = r.Err.Error(), true
		}
		e.Log.Add(s)
	} else if r.Err != nil && r.Outcome != Cancelled {
		e.note(r.Err.Error(), true)
	}
}

// special reports whether an Enron poll addresses the event log or an archive,
// whose replies do not follow the requested count.
func (p Poll) special(addr uint16) bool {
	return p.Reg32 && p.FC == 3 && (addr == 32 || addr >= 701 && addr <= 799)
}

func (p Poll) request(n modbus.Notation) ([]byte, bool, error) {
	addr, err := modbus.ParseAddress(p.Address, n, p.FC)
	if err != nil {
		return nil, false, err
	}
	if p.special(addr) {
		if p.Count < 0 || p.Count > 65535 {
			return nil, false, errors.New("the record number must be between 0 and 65535")
		}
		pdu := []byte{3}
		pdu = binary.BigEndian.AppendUint16(pdu, addr)
		return binary.BigEndian.AppendUint16(pdu, uint16(p.Count)), true, nil
	}
	pdu, err := modbus.ReadPDU(p.FC, addr, p.Count, p.Reg32)
	return pdu, false, err
}

// RunPoll sends one poll now and returns the result.
func (e *Engine) RunPoll(ctx context.Context, id string) (Result, error) {
	e.mu.Lock()
	var p Poll
	found := false
	for _, q := range e.cfg.Polls {
		if q.ID == id {
			p, found = q, true
		}
	}
	notation, retries := e.cfg.Notation, e.cfg.Connection.Retries
	wide := e.cfg.Connection.Wide
	e.mu.Unlock()
	if !found {
		return Result{}, errors.New("this poll no longer exists")
	}
	if p.Kind == ListKind {
		return e.runList(ctx, p, notation, retries, wide)
	}
	pdu, flexible, err := p.request(notation)
	if err == nil {
		err = checkUnit(p.Unit, wide)
	}
	var r Reply
	if err != nil {
		r = Reply{Outcome: Mismatch, Err: err, Started: time.Now()}
	} else {
		r = e.do(ctx, uint16(p.Unit), pdu, retries, func(o *Options) { o.Reg32, o.Flexible = p.Reg32, flexible })
	}
	res, ok := e.store(p, notation, r, len(r.Sent) > 0)
	if ok {
		e.logRow(p, res)
		e.Hub.Publish("result:"+p.ID, res)
	}
	return res, nil
}

func checkUnit(u int, wide bool) error {
	if hi := 255; !wide && (u < 0 || u > hi) {
		return errors.New("the unit ID must be between 0 and 255")
	}
	if u < 0 || u > 65535 {
		return errors.New("the unit ID must be between 0 and 65535")
	}
	return nil
}

func (e *Engine) store(p Poll, n modbus.Notation, r Reply, count bool) (Result, bool) {
	e.mu.Lock()
	defer e.mu.Unlock()
	exists := false
	for _, q := range e.cfg.Polls {
		if q.ID == p.ID { // decode with the newest settings
			exists = q.FC == p.FC && q.Address == p.Address && q.Count == p.Count && q.Reg32 == p.Reg32
			p = q
		}
	}
	res := e.results[p.ID]
	if res == nil {
		res = &Result{ID: p.ID}
	}
	if !exists {
		return *res, false
	}
	e.results[p.ID] = res
	if count {
		res.Stats.add(r)
	}
	res.Outcome, res.Time, res.Ms, res.Hints, res.Message = r.Outcome, r.Started, millis(r.Elapsed), r.Hints, ""
	if r.Err != nil {
		res.Message = r.Err.Error()
	}
	if r.Outcome == OK {
		res.pdu, res.RowsTime = r.PDU, r.Started
		res.Rows = decodeRows(p, e.cfg.Notation, r.PDU)
	}
	return *res, true
}

// decodeRows turns a read reply into the table of values.
func decodeRows(p Poll, n modbus.Notation, pdu []byte) []Row {
	rows := []Row{}
	if len(pdu) < 2 {
		return rows
	}
	start, err := modbus.ParseAddress(p.Address, n, p.FC)
	if err != nil {
		return rows
	}
	data := pdu[2:]
	if modbus.IsBitRead(p.FC) {
		for i, b := range modbus.UnpackBits(data, min(p.Count, len(data)*8)) {
			v, num := "0", 0.0
			if b {
				v, num = "1", 1
			}
			key := strconv.Itoa(i)
			rows = append(rows, Row{Key: key, Address: modbus.FormatAddress(int(start)+i, n, p.FC), Proto: int(start) + i,
				Name: p.Fields[key].Name, Type: string(modbus.Bit), Value: v, Num: &num})
		}
		return rows
	}
	rb := modbus.RegisterBytes(p.Reg32)
	special := p.special(start)
	for off := 0; off < len(data); {
		key := strconv.Itoa(off / 2)
		f := p.Fields[key]
		t, chars := f.Type, f.Chars
		if t.Size(chars) == 0 {
			t, chars = p.Type, p.Chars
		}
		size := t.Size(chars)
		row := Row{Key: key, Proto: int(start) + off/rb, Name: f.Name, Unit: f.Unit}
		row.Address = modbus.FormatAddress(row.Proto, n, p.FC)
		if special {
			row.Address = fmt.Sprintf("item %d", len(rows)+1)
		}
		if size > len(data)-off {
			row.Error = fmt.Sprintf("%s needs %d bytes, %d are left", t, size, len(data)-off)
			t, size = modbus.Hex16, min(2, len(data)-off)
		}
		row.Type = string(t)
		b := data[off : off+size]
		row.Hex = modbus.HexString(b)
		row.decode(t, b, p.Order, f.Scale, f.Offset)
		rows = append(rows, row)
		off += size
	}
	return rows
}

// SetPolling starts or stops the repeated polls.
func (e *Engine) SetPolling(on bool) {
	e.setStatus(func(s *Status) { s.Polling = on })
	e.mu.Lock()
	e.due = map[string]time.Time{}
	e.mu.Unlock()
	e.nudge()
}

func (e *Engine) pollLoop() {
	for {
		id, wait := e.next()
		if id != "" && wait <= 0 {
			_, _ = e.RunPoll(e.ctx, id)
			continue
		}
		if id == "" {
			wait = time.Hour
		}
		t := time.NewTimer(wait)
		select {
		case <-e.ctx.Done():
			t.Stop()
			return
		case <-e.wake:
		case <-t.C:
		}
		t.Stop()
	}
}

// next picks the poll that is due first and books its following run.
func (e *Engine) next() (string, time.Duration) {
	e.mu.Lock()
	defer e.mu.Unlock()
	if !e.st.Polling || e.st.State != "connected" {
		return "", 0
	}
	now := time.Now()
	var best *Poll
	var at time.Time
	for i := range e.cfg.Polls {
		p := &e.cfg.Polls[i]
		if !p.Enabled {
			continue
		}
		if _, ok := e.due[p.ID]; !ok {
			e.due[p.ID] = now
		}
		if d := e.due[p.ID]; best == nil || d.Before(at) {
			best, at = p, d
		}
	}
	if best == nil {
		return "", 0
	}
	if wait := at.Sub(now); wait > 0 {
		return best.ID, wait
	}
	following := at.Add(time.Duration(best.IntervalMs) * time.Millisecond)
	if !following.After(now) { // behind schedule: go to the back of the queue
		following = now.Add(time.Millisecond)
	}
	e.due[best.ID] = following
	return best.ID, 0
}

// ResetStats clears the counters of all polls.
func (e *Engine) ResetStats() {
	e.mu.Lock()
	var out []Result
	for _, r := range e.results {
		r.Stats = Stats{}
		out = append(out, *r)
	}
	e.mu.Unlock()
	for _, r := range out {
		e.Hub.Publish("result:"+r.ID, r)
	}
}

// valueLog writes the values of one poll to a CSV file.
type valueLog struct {
	f      *os.File
	w      *csv.Writer
	header string
	part   int
}

// StartLog begins logging every reply to CSV files.
func (e *Engine) StartLog() (string, error) {
	dir, err := ui.DocumentsDir("logs")
	if err != nil {
		return "", fmt.Errorf("the log folder could not be created: %w", err)
	}
	base := filepath.Join(dir, time.Now().Format("2006-01-02 150405"))
	dir = base
	for i := 2; ; i++ {
		err := os.Mkdir(dir, 0o755)
		if err == nil {
			break
		}
		if !os.IsExist(err) {
			return "", fmt.Errorf("the log folder could not be created: %w", err)
		}
		dir = fmt.Sprintf("%s-%d", base, i)
	}
	e.mu.Lock()
	e.logs = map[string]*valueLog{}
	e.mu.Unlock()
	e.setStatus(func(s *Status) { s.LogDir = dir })
	return dir, nil
}

// StopLog closes the CSV files.
func (e *Engine) StopLog() {
	e.mu.Lock()
	for _, l := range e.logs {
		l.w.Flush()
		l.f.Close()
	}
	e.logs = nil
	e.mu.Unlock()
	e.setStatus(func(s *Status) { s.LogDir = "" })
}

func (e *Engine) logRow(p Poll, r Result) {
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.logs == nil {
		return
	}
	head := []string{"time", "status", "response ms"}
	line := []string{r.Time.Format("2006-01-02 15:04:05.000"), string(r.Outcome), ""}
	if r.Message != "" {
		line[1] = r.Message
	}
	if r.Ms > 0 {
		line[2] = strconv.FormatFloat(r.Ms, 'f', 1, 64)
	}
	for _, row := range r.Rows {
		h := strings.TrimSpace(row.Address + " " + row.Name)
		if row.Unit != "" {
			h += " (" + row.Unit + ")"
		}
		head = append(head, h)
		if r.Outcome == OK || p.Kind == ListKind { // lists have no value where a read failed
			line = append(line, row.Value)
		}
	}
	l := e.logs[p.ID]
	key := strings.Join(head, "\x00")
	if l == nil || (len(r.Rows) > 0 && l.header != key) {
		// New layout: start another file so that columns always match.
		part := 1
		if l != nil {
			l.w.Flush()
			l.f.Close()
			part = l.part + 1
		}
		name := fileName(p)
		if part > 1 {
			name += fmt.Sprintf(" part %d", part)
		}
		f, err := os.Create(filepath.Join(e.st.LogDir, name+".csv"))
		if err != nil {
			go e.note("Logging failed: "+err.Error(), true)
			return
		}
		l = &valueLog{f: f, w: csv.NewWriter(f), header: key, part: part}
		e.logs[p.ID] = l
		_ = l.w.Write(head)
	}
	_ = l.w.Write(line)
	l.w.Flush()
	if err := l.w.Error(); err != nil {
		go e.note("Logging failed: "+err.Error(), true)
	}
}

func fileName(p Poll) string {
	s := strings.Map(func(r rune) rune {
		if strings.ContainsRune(`<>:"/\|?*`, r) || r < 32 {
			return '_'
		}
		return r
	}, p.Name)
	if r := []rune(s); len(r) > 60 {
		s = string(r[:60])
	}
	return strings.Trim(s+" "+p.ID, " .")
}
