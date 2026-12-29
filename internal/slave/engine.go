package slave

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math/rand/v2"
	"net"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/K0I05/OpenLogic/internal/link"
	"github.com/K0I05/OpenLogic/internal/modbus"
	"github.com/K0I05/OpenLogic/internal/traffic"
	"github.com/K0I05/OpenLogic/internal/ui"
)

// Connection says where the slave listens.
type Connection struct {
	Kind   string      `json:"kind"` // serial or tcp
	Mode   modbus.Mode `json:"mode"`
	Host   string      `json:"host"` // local address to listen on
	Port   int         `json:"port"`
	Serial link.Serial `json:"serial"`
	Wide   bool        `json:"wide"`
	Echo   bool        `json:"echo"`
}

// Faults are deliberate errors for testing masters. Percentages are the
// chance per request.
type Faults struct {
	On        bool `json:"on"`
	DelayMs   int  `json:"delayMs"`
	JitterMs  int  `json:"jitterMs"`
	Drop      int  `json:"drop"`
	Damage    int  `json:"damage"`
	Exception int  `json:"exception"`
	Code      int  `json:"code"`
}

// Config is everything a session stores.
type Config struct {
	Version    int             `json:"version"`
	App        string          `json:"app"`
	Connection Connection      `json:"connection"`
	Units      string          `json:"units"`
	Notation   modbus.Notation `json:"notation"`
	Identity   Identity        `json:"identity"`
	Faults     Faults          `json:"faults"`
	Blocks     []Block         `json:"blocks"`
}

// Status is the state shown in the interface.
type Status struct {
	State   string   `json:"state"` // stopped, starting, running
	Message string   `json:"message"`
	Clients []string `json:"clients"`
}

// Check is one step of examining a request.
type Check struct {
	Name string `json:"name"`
	OK   bool   `json:"ok"`
}

// Request describes the last request for the interface.
type Request struct {
	Time    time.Time `json:"time"`
	Summary string    `json:"summary"`
	Result  string    `json:"result"`
	Checks  []Check   `json:"checks"`
}

// Counters summarises the traffic since the last reset.
type Counters struct {
	Requests   int `json:"requests"`
	Answered   int `json:"answered"`
	Exceptions int `json:"exceptions"`
	OtherUnits int `json:"otherUnits"`
	Damaged    int `json:"damaged"`
	Faults     int `json:"faults"`
}

// Cell is a live value.
type Cell struct {
	Address string `json:"address"`
	Value   string `json:"value"`
	Hex     string `json:"hex"`
	Type    string `json:"type"`
	Base    string `json:"base"`
	Name    string `json:"name"`
}

// Engine runs the simulated device.
type Engine struct {
	Hub *ui.Hub
	Log *traffic.Log

	mu      sync.Mutex
	cfg     Config // Blocks here are the source of block settings, not values
	dev     device
	st      Status
	last    *Request
	count   Counters
	clients map[string]bool
	epoch   time.Time
	stop    context.CancelFunc
	done    chan struct{}
	quit    chan struct{}
}

// New creates a stopped slave.
func New(cfg Config) (*Engine, error) {
	e := &Engine{Hub: ui.NewHub(), clients: map[string]bool{}, epoch: time.Now(), quit: make(chan struct{})}
	e.Log = traffic.New(20000, e.Hub.Traffic)
	e.st = Status{State: "stopped", Clients: []string{}}
	if err := e.apply(cfg, false); err != nil {
		return nil, err
	}
	go func() {
		t := time.NewTicker(100 * time.Millisecond)
		defer t.Stop()
		for {
			select {
			case <-e.quit:
				return
			case now := <-t.C:
				e.tick(now)
			}
		}
	}()
	return e, nil
}

// Close stops the slave for good.
func (e *Engine) Close() {
	e.Stop()
	close(e.quit)
}

func (e *Engine) tick(now time.Time) {
	e.mu.Lock()
	defer e.mu.Unlock()
	for _, m := range e.dev.blocks {
		m.tick(e.epoch, now)
		if m.dirty {
			m.dirty = false
			e.Hub.Publish("block:"+m.ID, e.cells(m))
		}
	}
}

func (e *Engine) cells(m *memory) map[string]any {
	out := make([]Cell, len(m.Items))
	for i, s := range m.spans {
		c := Cell{Value: m.text(i), Type: string(s.t), Base: m.Items[i].Value, Name: m.Items[i].Name}
		c.Address = modbus.FormatAddress(m.start+s.off/m.width(), e.cfg.Notation, m.FC)
		if !m.bits() {
			c.Hex = modbus.HexString(m.data[s.off : s.off+s.size])
		}
		out[i] = c
	}
	return map[string]any{"id": m.ID, "cells": out}
}

// Config returns the configuration with current base values.
func (e *Engine) Config() Config {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.snapshot()
}

func (e *Engine) snapshot() Config {
	c := e.cfg
	c.Blocks = make([]Block, len(e.dev.blocks))
	for i, m := range e.dev.blocks {
		c.Blocks[i] = m.Block
		c.Blocks[i].Items = append([]Item{}, m.Items...)
	}
	return c
}

// apply checks and activates a configuration. With keep, values that the
// slave already holds win over those in c, because a master may have changed
// them since the interface last looked.
func (e *Engine) apply(c Config, keep bool) error {
	if !c.Connection.Mode.Valid() {
		return fmt.Errorf("unknown framing %q", c.Connection.Mode)
	}
	if c.Connection.Kind == "serial" && c.Connection.Mode == modbus.TCP {
		return errors.New("a serial port needs RTU or ASCII framing")
	}
	if c.Connection.Mode == modbus.TCP {
		c.Connection.Wide = false
	}
	if c.Notation == "" {
		c.Notation = modbus.Zero
	}
	for _, s := range []string{c.Identity.Vendor, c.Identity.Product, c.Identity.Revision} {
		if len(s) > 60 {
			return errors.New("identity texts can be at most 60 characters")
		}
	}
	units, err := parseUnits(c.Units)
	if err != nil {
		return err
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	old := map[string]*memory{}
	for _, m := range e.dev.blocks {
		old[m.ID] = m
	}
	next := device{units: units, id: c.Identity}
	seen := map[string]bool{}
	for _, b := range c.Blocks {
		if b.ID == "" || seen[b.ID] {
			return errors.New("every block needs its own ID")
		}
		seen[b.ID] = true
		if o := old[b.ID]; keep && o != nil {
			b.Items = append([]Item{}, b.Items...)
			for i := range b.Items {
				if i < len(o.Items) {
					b.Items[i].Value = o.Items[i].Value
				}
			}
		}
		m, err := build(b, c.Notation)
		if err != nil {
			return err
		}
		next.blocks = append(next.blocks, m)
	}
	e.dev = next
	c.Version = 1
	e.cfg = c
	return nil
}

// SetConfig changes the settings but keeps current values.
func (e *Engine) SetConfig(c Config) error { return e.apply(c, true) }

// LoadJSON restores a saved configuration, values included.
func (e *Engine) LoadJSON(b []byte) error {
	var c Config
	if err := json.Unmarshal(b, &c); err != nil {
		return errors.New("this is not a valid configuration file")
	}
	if app := e.Config().App; c.App != app {
		return fmt.Errorf("this file belongs to %q, not to this program", c.App)
	}
	return e.apply(c, false)
}

// SetValue changes one value from the interface.
func (e *Engine) SetValue(block string, item int, text string) error {
	e.mu.Lock()
	defer e.mu.Unlock()
	for _, m := range e.dev.blocks {
		if m.ID == block && item >= 0 && item < len(m.Items) {
			return m.set(item, text)
		}
	}
	return errors.New("this value no longer exists")
}

func (e *Engine) setStatus(f func(*Status)) {
	e.mu.Lock()
	f(&e.st)
	e.st.Clients = []string{}
	for c := range e.clients {
		e.st.Clients = append(e.st.Clients, c)
	}
	sort.Strings(e.st.Clients)
	st := e.st
	e.mu.Unlock()
	e.Hub.Publish("status", st)
}

func (e *Engine) note(text string, bad bool) {
	e.Log.Add(traffic.Entry{Dir: "note", Note: text, Bad: bad})
}

// Start opens the port or listens for connections.
func (e *Engine) Start() error {
	e.mu.Lock()
	if e.stop != nil {
		e.mu.Unlock()
		return nil
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	e.stop, e.done = cancel, done
	c := e.cfg.Connection
	e.mu.Unlock()
	fail := func(err error) error {
		cancel()
		e.mu.Lock()
		e.stop = nil
		e.mu.Unlock()
		close(done)
		e.note(err.Error(), true)
		e.setStatus(func(s *Status) { s.State, s.Message = "stopped", err.Error() })
		return err
	}
	if c.Kind == "serial" {
		conn, err := link.OpenSerial(c.Serial)
		if err != nil {
			return fail(err)
		}
		e.setStatus(func(s *Status) { s.State, s.Message = "running", c.Serial.String() })
		e.note("Listening on "+c.Serial.String(), false)
		go e.runSerial(ctx, conn, c, done)
		return nil
	}
	if c.Port < 1 || c.Port > 65535 {
		return fail(errors.New("the port must be between 1 and 65535"))
	}
	addr := net.JoinHostPort(strings.TrimSpace(c.Host), strconv.Itoa(c.Port))
	l, err := net.Listen("tcp", addr)
	if err != nil {
		if strings.Contains(err.Error(), "permission denied") {
			err = fmt.Errorf("port %d needs administrator rights on Linux; use a port above 1023, such as 1502", c.Port)
		} else if strings.Contains(err.Error(), "in use") || strings.Contains(err.Error(), "Only one usage") {
			err = fmt.Errorf("port %d is in use by another program", c.Port)
		}
		return fail(err)
	}
	e.setStatus(func(s *Status) { s.State, s.Message = "running", "TCP port "+strconv.Itoa(c.Port) })
	e.note("Listening on "+l.Addr().String(), false)
	go e.runTCP(ctx, l, c, done)
	return nil
}

// Stop closes the port and waits until it is free.
func (e *Engine) Stop() {
	e.mu.Lock()
	stop, done := e.stop, e.done
	e.mu.Unlock()
	if stop == nil {
		return
	}
	stop()
	<-done
	e.mu.Lock()
	e.stop = nil
	e.mu.Unlock()
	e.setStatus(func(s *Status) { s.State, s.Message = "stopped", "" })
	e.note("Stopped", false)
}

func (e *Engine) runSerial(ctx context.Context, conn link.Conn, c Connection, done chan struct{}) {
	defer close(done)
	quiet := max(25*time.Millisecond, c.Serial.CharTime()*7/2)
	for {
		err := e.serve(ctx, conn, c, quiet)
		conn.Close()
		if ctx.Err() != nil {
			return
		}
		e.note("The port failed: "+err.Error()+". Trying to reopen it.", true)
		e.setStatus(func(s *Status) { s.State, s.Message = "starting", err.Error() })
		for {
			select {
			case <-ctx.Done():
				return
			case <-time.After(2 * time.Second):
			}
			if conn, err = link.OpenSerial(c.Serial); err == nil {
				break
			}
		}
		e.note("Listening again on "+c.Serial.String(), false)
		e.setStatus(func(s *Status) { s.State, s.Message = "running", c.Serial.String() })
	}
}

func (e *Engine) runTCP(ctx context.Context, l net.Listener, c Connection, done chan struct{}) {
	var wg sync.WaitGroup
	defer close(done)
	defer wg.Wait()
	context.AfterFunc(ctx, func() { l.Close() })
	for {
		nc, err := l.Accept()
		if err != nil {
			if ctx.Err() != nil {
				return
			}
			time.Sleep(50 * time.Millisecond)
			continue
		}
		who := nc.RemoteAddr().String()
		wg.Add(1)
		go func() {
			defer wg.Done()
			defer nc.Close()
			set := func(on bool) {
				e.mu.Lock()
				if on {
					e.clients[who] = true
				} else {
					delete(e.clients, who)
				}
				e.mu.Unlock()
				e.setStatus(func(*Status) {})
			}
			set(true)
			e.note(who+" connected", false)
			_ = e.serve(ctx, link.WrapNet(nc), c, 150*time.Millisecond)
			set(false)
			e.note(who+" disconnected", false)
		}()
	}
}

// serve reads requests from one connection until it fails or ctx ends.
func (e *Engine) serve(ctx context.Context, conn link.Conn, c Connection, quiet time.Duration) error {
	var (
		buf     []byte
		chunk   [1024]byte
		last    time.Time
		echo    []byte // our last reply, when the adapter repeats it
		foreign []byte // the last frame that was for another unit
	)
	for ctx.Err() == nil {
		n, err := conn.Read(chunk[:], 10*time.Millisecond)
		if n > 0 {
			buf = append(buf, chunk[:n]...)
			last = time.Now()
		}
		if err != nil && n == 0 {
			return err
		}
		settled := time.Since(last) >= quiet
		if echo != nil && len(buf) > 0 {
			if bytes.HasPrefix(buf, echo) {
				buf, echo = buf[len(echo):], nil
			} else if bytes.HasPrefix(echo, buf) && !settled {
				continue
			} else {
				echo = nil
			}
		}
		for len(buf) > 0 && ctx.Err() == nil {
			f, used, err := modbus.DecodeRequest(c.Mode, buf, c.Wide)
			if err == nil {
				raw := append([]byte(nil), buf[:used]...)
				buf = buf[used:]
				again := bytes.Equal(raw, foreign)
				served, sent := e.request(ctx, conn, c, f, raw, again)
				foreign = nil
				if !served && !again {
					foreign = raw
				}
				if c.Echo && len(sent) > 0 {
					echo = sent
				}
				continue
			}
			// On a shared bus the replies of other devices pass by as well.
			if c.Mode == modbus.RTU {
				if g, used, e2 := modbus.DecodeResponse(c.Mode, buf, c.Wide); e2 == nil {
					e.overheard(c, g, buf[:used])
					buf = buf[used:]
					continue
				}
			}
			if errors.Is(err, modbus.ErrIncomplete) && !settled {
				break
			}
			if c.Mode == modbus.RTU {
				if !settled {
					break
				}
				if g, e2 := modbus.DecodeWhole(buf, c.Wide); e2 == nil {
					raw := append([]byte(nil), buf...)
					buf = nil
					e.request(ctx, conn, c, g, raw, false)
					continue
				}
				if _, start, _, ok := modbus.FindRTU(buf, c.Wide, false); ok {
					e.damaged(c, buf[:start], "stray bytes before a request")
					buf = buf[start:]
					continue
				}
			}
			if used <= 0 || used > len(buf) {
				used = len(buf)
			}
			text := err.Error()
			if errors.Is(err, modbus.ErrIncomplete) {
				text = "incomplete or unreadable request; check baud rate, parity and framing"
			}
			e.damaged(c, buf[:used], text)
			buf = buf[used:]
			if c.Mode == modbus.TCP {
				return errors.New("the client does not speak Modbus TCP")
			}
		}
	}
	return ctx.Err()
}

func (e *Engine) damaged(c Connection, raw []byte, why string) {
	e.Log.Add(traffic.Entry{Dir: "rx", Raw: raw, Mode: c.Mode, Wide: c.Wide, Note: why, Bad: true})
	e.mu.Lock()
	e.count.Damaged++
	e.last = &Request{Time: time.Now(), Summary: "Unreadable request", Result: why, Checks: []Check{{"Frame is intact", false}}}
	e.publish()
	e.mu.Unlock()
}

func (e *Engine) overheard(c Connection, f modbus.Frame, raw []byte) {
	e.Log.Add(traffic.Entry{Dir: "rx", Raw: raw, Mode: c.Mode, Wide: c.Wide, Response: true, Note: fmt.Sprintf("reply from unit %d on the same bus", f.Unit)})
}

// publish sends counters and the last request. The caller holds mu.
func (e *Engine) publish() {
	e.Hub.Publish("activity", map[string]any{"last": e.last, "count": e.count})
}

func summary(f modbus.Frame) string {
	s := fmt.Sprintf("Unit %d, %s", f.Unit, strings.ToLower(modbus.FunctionName(f.PDU[0])))
	if len(f.PDU) >= 5 && (f.PDU[0] <= 6 || f.PDU[0] == 15 || f.PDU[0] == 16) {
		s += fmt.Sprintf(", address %d", int(f.PDU[1])<<8|int(f.PDU[2]))
		if f.PDU[0] != 5 && f.PDU[0] != 6 {
			s += fmt.Sprintf(", count %d", int(f.PDU[3])<<8|int(f.PDU[4]))
		}
	}
	return s
}

func chance(pct int) bool { return pct > 0 && rand.IntN(100) < pct }

// request answers one intact request. served is false when it was meant for
// another unit.
func (e *Engine) request(ctx context.Context, conn link.Conn, c Connection, f modbus.Frame, raw []byte, repeat bool) (served bool, sent []byte) {
	in := traffic.Entry{Dir: "rx", Raw: raw, Mode: c.Mode, Wide: c.Wide, Note: summary(f)}
	out := traffic.Entry{Dir: "tx", Mode: c.Mode, Wide: c.Wide, Response: true}
	broadcast := f.Unit == 0 && c.Mode != modbus.TCP

	e.mu.Lock()
	ok := broadcast || e.dev.units.has(int(f.Unit))
	req := &Request{Time: time.Now(), Summary: summary(f), Checks: []Check{{"Frame is intact", true}, {"Unit ID is ours", ok}}}
	if !ok {
		in.Note += ", for another unit"
		if repeat {
			in.Response, in.Note = true, fmt.Sprintf("reply from unit %d on the same bus", f.Unit)
		}
		req.Result = "Ignored, because it is for another unit"
		e.count.OtherUnits++
		e.last = req
		e.publish()
		e.mu.Unlock()
		e.Log.Add(in)
		return false, nil
	}
	e.count.Requests++
	fault := e.cfg.Faults
	forced := fault.On && chance(fault.Exception) && !broadcast
	var resp []byte
	if forced {
		resp = []byte{f.PDU[0] | 0x80, byte(max(1, min(fault.Code, 255)))}
	} else if broadcast {
		resp = e.dev.broadcast(f.PDU)
	} else {
		resp = e.dev.handle(int(f.Unit), f.PDU)
	}
	code := byte(0)
	if len(resp) > 1 && resp[0]&0x80 != 0 {
		code = resp[1]
	}
	req.Checks = append(req.Checks, Check{"Function is supported", code != 1}, Check{"Address exists", code != 1 && code != 2}, Check{"Values are valid", code == 0 || code > 3})
	req.Result = "Answered"
	ex := modbus.Exception{Function: f.PDU[0], Code: code}
	if code != 0 {
		req.Result = "Refused with " + ex.Error()
		out.Note, out.Bad = ex.Error(), true
		e.count.Exceptions++
	}
	drop := fault.On && chance(fault.Drop)
	damage := fault.On && chance(fault.Damage)
	switch {
	case broadcast:
		req.Result = "Carried out as a broadcast, without a reply"
	case drop:
		req.Result = "Deliberately not answered"
	case damage:
		req.Result = "Answered with a deliberately damaged reply"
	case forced:
		req.Result += ", as a deliberate fault"
	}
	if drop || damage || forced {
		e.count.Faults++
	}
	if !broadcast && !drop {
		e.count.Answered++
	}
	e.last = req
	e.publish()
	e.mu.Unlock()

	e.Log.Add(in)
	if broadcast {
		return true, nil
	}
	if fault.On {
		wait := time.Duration(max(0, fault.DelayMs)) * time.Millisecond
		if fault.JitterMs > 0 {
			wait += time.Duration(rand.IntN(fault.JitterMs+1)) * time.Millisecond
		}
		select {
		case <-ctx.Done():
			return true, nil
		case <-time.After(wait):
		}
	} else if c.Kind == "serial" && c.Mode == modbus.RTU {
		time.Sleep(max(c.Serial.CharTime()*7/2, 1750*time.Microsecond))
	}
	if drop {
		e.note("Reply deliberately dropped", true)
		return true, nil
	}
	b, err := modbus.Encode(c.Mode, modbus.Frame{TxID: f.TxID, Unit: f.Unit, PDU: resp}, c.Wide)
	if err != nil {
		e.note(err.Error(), true)
		return true, nil
	}
	if damage {
		switch c.Mode {
		case modbus.TCP:
			b[1] ^= 0x55 // wrong transaction ID
			out.Note = "deliberately wrong transaction ID"
		case modbus.ASCII:
			b[len(b)-3] ^= 1
			out.Note = "deliberately wrong checksum"
		default:
			b[len(b)-1] ^= 0x55
			out.Note = "deliberately wrong checksum"
		}
		out.Bad = true
	}
	if err := conn.Write(b); err != nil {
		e.note("Sending the reply failed: "+err.Error(), true)
		return true, nil
	}
	out.Raw = b
	e.Log.Add(out)
	return true, b
}

// Reset clears the counters.
func (e *Engine) Reset() {
	e.mu.Lock()
	e.count, e.last = Counters{}, nil
	e.publish()
	e.mu.Unlock()
}
