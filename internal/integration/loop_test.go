// Package integration runs the real master against the real slave.
package integration

import (
	"context"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/K0I05/OpenLogic/internal/link"
	"github.com/K0I05/OpenLogic/internal/master"
	"github.com/K0I05/OpenLogic/internal/modbus"
	"github.com/K0I05/OpenLogic/internal/slave"
)

func items(v ...string) []slave.Item {
	out := make([]slave.Item, len(v))
	for i := range v {
		out[i].Value = v[i]
	}
	return out
}

func deviceConfig(c slave.Connection) slave.Config {
	b := func(id string, fc byte, addr string, t modbus.Type, v ...string) slave.Block {
		return slave.Block{ID: id, Name: id, Enabled: true, FC: fc, Address: addr, Type: t, Order: modbus.ABCD, Items: items(v...)}
	}
	enron := b("enron", 3, "7001", modbus.F32, "1.5", "2.5", "3.5")
	enron.Reg32 = true
	locked := b("locked", 3, "300", modbus.U16, "7")
	locked.ReadOnly = true
	swapped := b("swapped", 3, "200", modbus.F32, "12.25")
	swapped.Order = modbus.CDAB
	return slave.Config{App: "t", Units: "1,5-6", Connection: c, Notation: modbus.Zero,
		Identity: slave.Identity{Vendor: "Acme", Product: "Sim", Revision: "2.1"},
		Blocks: []slave.Block{
			b("regs", 3, "0", modbus.U16, "10", "20", "30", "40", "50"), b("more", 3, "5", modbus.I16, "-6", "-7"),
			b("inputs", 4, "0", modbus.U16, "111", "222"), b("coils", 1, "0", modbus.Bit, "1", "0", "1", "1", "0", "0", "0", "0", "0", "1"),
			b("switches", 2, "10", modbus.Bit, "0", "1"), enron, locked, swapped,
		}}
}

func poll(id string, unit int, fc byte, addr string, n int, t modbus.Type) master.Poll {
	return master.Poll{ID: id, Name: id, Unit: unit, FC: fc, Address: addr, Count: n, Type: t, Order: modbus.ABCD}
}

func values(r master.Result) string {
	var v []string
	for _, row := range r.Rows {
		v = append(v, row.Value)
	}
	return strings.Join(v, " ")
}

func waitConnected(t *testing.T, m *master.Engine) {
	t.Helper()
	m.Connect()
	for i := 0; i < 200; i++ {
		for _, e := range m.Log.Last(5) {
			if strings.HasPrefix(e.Note, "Connected") {
				return
			}
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatal("no connection")
}

func freePort(t *testing.T) int {
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	return l.Addr().(*net.TCPAddr).Port
}

func pair(t *testing.T, sc slave.Connection, mc master.Connection) (*master.Engine, *slave.Engine) {
	t.Helper()
	s, err := slave.New(deviceConfig(sc))
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Start(); err != nil {
		t.Fatal(err)
	}
	if mc.TimeoutMs == 0 {
		mc.TimeoutMs = 400
	}
	m := master.New(master.Config{App: "t", Connection: mc, Notation: modbus.Zero, Polls: []master.Poll{
		poll("regs", 1, 3, "0", 7, modbus.U16), poll("inputs", 5, 4, "0", 2, modbus.U16), poll("coils", 1, 1, "0", 10, modbus.Bit),
		poll("switches", 1, 2, "10", 2, modbus.Bit), poll("gap", 1, 3, "5", 4, modbus.U16), poll("nobody", 9, 3, "0", 1, modbus.U16),
		{ID: "enron", Unit: 1, FC: 3, Address: "7001", Count: 3, Reg32: true, Type: modbus.F32, Order: modbus.ABCD},
		{ID: "swapped", Unit: 1, FC: 3, Address: "200", Count: 2, Type: modbus.F32, Order: modbus.CDAB},
	}})
	t.Cleanup(func() { m.Close(); s.Close() })
	waitConnected(t, m)
	return m, s
}

func exercise(t *testing.T, m *master.Engine, s *slave.Engine) {
	ctx := context.Background()
	want := func(id, vals string) {
		t.Helper()
		r, err := m.RunPoll(ctx, id)
		if err != nil || r.Outcome != master.OK || values(r) != vals {
			t.Errorf("%s: %s %q %q, want %q", id, r.Outcome, r.Message, values(r), vals)
		}
	}
	want("regs", "10 20 30 40 50 65530 65529") // spans two blocks
	want("inputs", "111 222")
	want("coils", "1 0 1 1 0 0 0 0 0 1")
	want("switches", "0 1")
	want("enron", "1.5 2.5 3.5")
	want("swapped", "12.25")
	if r, _ := m.RunPoll(ctx, "gap"); r.Outcome != master.Exception || !strings.Contains(r.Message, "exception 2") {
		t.Errorf("gap: %+v", r)
	}
	if r, _ := m.RunPoll(ctx, "nobody"); r.Outcome != master.Timeout || len(r.Hints) == 0 {
		t.Errorf("nobody: %+v", r)
	}

	w := master.WriteRequest{Unit: 1, FC: 0, Address: "1", Type: modbus.U16, Values: []string{"21"}}
	if _, err := m.Write(ctx, w); err == nil {
		t.Error("write went through while locked")
	}
	app := master.NewApp("t", "t", m)
	if _, err := app.Calls["unlock"](ctx, []byte(`{"on":true}`)); err != nil {
		t.Fatal(err)
	}
	write := func(w master.WriteRequest, ok bool) {
		t.Helper()
		a, err := m.Write(ctx, w)
		if err != nil || (a.Outcome == master.OK) != ok {
			t.Errorf("write %+v: %+v %v", w, a, err)
		}
	}
	write(w, true)
	write(master.WriteRequest{Unit: 1, FC: 16, Address: "2", Type: modbus.I16, Values: []string{"31", "-1"}}, true)
	write(master.WriteRequest{Unit: 1, FC: 22, Address: "4", And: "0x00F0", Or: "0x0005"}, true) // 50 = 0x32 becomes 0x35
	write(master.WriteRequest{Unit: 1, FC: 16, Address: "300", Type: modbus.U16, Values: []string{"1"}}, false)
	write(master.WriteRequest{Unit: 1, FC: 16, Address: "6", Type: modbus.U16, Values: []string{"9", "9"}}, false) // half outside
	want("regs", "10 21 31 65535 53 65530 65529")
	write(master.WriteRequest{Unit: 1, FC: 5, Address: "1", Values: []string{"on"}}, true)
	write(master.WriteRequest{Unit: 1, FC: 15, Address: "4", Values: []string{"1", "1", "1", "1", "1"}}, true)
	want("coils", "1 1 1 1 1 1 1 1 1 1")
	write(master.WriteRequest{Unit: 1, FC: 0, Address: "7002", Reg32: true, Type: modbus.F32, Values: []string{"9.75"}}, true)
	write(master.WriteRequest{Unit: 1, FC: 16, Address: "7003", Reg32: true, Type: modbus.F32, Values: []string{"8.5"}}, true)
	want("enron", "1.5 9.75 8.5")

	if a, err := m.Identify(ctx, 1); err != nil || !strings.Contains(strings.Join(a.Lines, "|"), "Vendor: Acme|Product code: Sim|Revision: 2.1|Server ID: Sim") {
		t.Errorf("identify: %+v %v", a, err)
	}
	if a, err := m.Raw(ctx, master.RawRequest{Unit: 1, Hex: "08 00 00 AB CD"}); err != nil || a.Outcome != master.OK {
		t.Errorf("loopback: %+v %v", a, err)
	}
	if a, err := m.Raw(ctx, master.RawRequest{Unit: 1, Hex: "17 0000 0001 0000 0001 02 0063"}); err != nil || a.Outcome != master.OK || !strings.Contains(a.Reply, "00 63") && !strings.Contains(a.Reply, "3A 30") {
		t.Errorf("read/write: %+v %v", a, err)
	}
	// The slave's own view of what the master wrote.
	for _, b := range s.Config().Blocks {
		if b.ID == "regs" && (b.Items[0].Value != "99" || b.Items[1].Value != "21") {
			t.Errorf("slave values: %+v", b.Items)
		}
	}
}

func TestOverTCP(t *testing.T) {
	for _, mode := range []modbus.Mode{modbus.TCP, modbus.RTU, modbus.ASCII} {
		t.Run(string(mode), func(t *testing.T) {
			t.Parallel()
			p := freePort(t)
			m, s := pair(t, slave.Connection{Kind: "tcp", Mode: mode, Host: "127.0.0.1", Port: p}, master.Connection{Kind: "tcp", Mode: mode, Host: "127.0.0.1", Port: p})
			exercise(t, m, s)
		})
	}
}

// ports makes a pair of linked virtual serial ports.
func ports(t *testing.T) (string, string) {
	t.Helper()
	if _, err := exec.LookPath("socat"); err != nil {
		t.Skip("socat is not installed")
	}
	d := t.TempDir()
	a, b := filepath.Join(d, "a"), filepath.Join(d, "b")
	c := exec.Command("socat", "pty,raw,echo=0,link="+a, "pty,raw,echo=0,link="+b)
	if err := c.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { c.Process.Kill(); c.Wait() })
	for i := 0; i < 100; i++ {
		if _, err := os.Stat(b); err == nil {
			return a, b
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatal("no virtual ports")
	return "", ""
}

func serialSet(port string) link.Serial {
	return link.Serial{Port: port, Baud: 19200, DataBits: 8, Parity: "none", StopBits: "1"}
}

func TestOverSerial(t *testing.T) {
	for _, mode := range []modbus.Mode{modbus.RTU, modbus.ASCII} {
		t.Run(string(mode), func(t *testing.T) {
			t.Parallel()
			a, b := ports(t)
			m, s := pair(t, slave.Connection{Kind: "serial", Mode: mode, Serial: serialSet(a)}, master.Connection{Kind: "serial", Mode: mode, Serial: serialSet(b)})
			exercise(t, m, s)
		})
	}
}

func scan(t *testing.T, m *master.Engine, q master.ScanRequest) master.ScanState {
	t.Helper()
	if err := m.StartScan(q); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 1000; i++ {
		time.Sleep(10 * time.Millisecond)
		if s := m.LastScan(); s != nil && !s.Running {
			return *s
		}
	}
	t.Fatal("the search did not end")
	return master.ScanState{}
}

func TestSearches(t *testing.T) {
	p := freePort(t)
	m, _ := pair(t, slave.Connection{Kind: "tcp", Mode: modbus.TCP, Host: "127.0.0.1", Port: p}, master.Connection{Kind: "tcp", Mode: modbus.TCP, Host: "127.0.0.1", Port: p})
	s := scan(t, m, master.ScanRequest{Kind: "units", From: 1, To: 8, FC: 3, Address: "0", Timeout: 60})
	if len(s.Found) != 3 || s.Found[0].Unit != 1 || s.Found[1].Unit != 5 || s.Found[2].Unit != 6 {
		t.Errorf("units: %+v", s)
	}
	s = scan(t, m, master.ScanRequest{Kind: "registers", Unit: 1, FC: 3, From: 0, To: 400, Timeout: 200})
	got := ""
	for _, f := range s.Found {
		got += f.Title + ";"
	}
	if got != "0 to 6;200 to 201;300;" {
		t.Errorf("registers: %s %s", got, s.Message)
	}
}

func TestFaultsAndRecovery(t *testing.T) {
	for _, mode := range []modbus.Mode{modbus.TCP, modbus.RTU, modbus.ASCII} {
		t.Run(string(mode), func(t *testing.T) {
			t.Parallel()
			p := freePort(t)
			m, s := pair(t, slave.Connection{Kind: "tcp", Mode: mode, Host: "127.0.0.1", Port: p}, master.Connection{Kind: "tcp", Mode: mode, Host: "127.0.0.1", Port: p, TimeoutMs: 250})
			try := func(f slave.Faults, want master.Outcome) {
				t.Helper()
				f.On = true
				c := s.Config()
				c.Faults = f
				if err := s.SetConfig(c); err != nil {
					t.Fatal(err)
				}
				if r, _ := m.RunPoll(context.Background(), "regs"); r.Outcome != want {
					t.Errorf("%+v gave %s %s", f, r.Outcome, r.Message)
				}
			}
			bad := master.Damaged
			if mode == modbus.TCP {
				bad = master.Timeout
			}
			try(slave.Faults{Drop: 100}, master.Timeout)
			try(slave.Faults{Damage: 100}, bad)
			try(slave.Faults{Exception: 100, Code: 6}, master.Exception)
			try(slave.Faults{DelayMs: 100}, master.OK)
			try(slave.Faults{DelayMs: 400}, master.Timeout)
			time.Sleep(200 * time.Millisecond) // let the late reply arrive
			try(slave.Faults{}, master.OK)
		})
	}
}

func TestReconnects(t *testing.T) {
	p := freePort(t)
	m, s := pair(t, slave.Connection{Kind: "tcp", Mode: modbus.TCP, Host: "127.0.0.1", Port: p}, master.Connection{Kind: "tcp", Mode: modbus.TCP, Host: "127.0.0.1", Port: p, Reconnect: true})
	ctx := context.Background()
	s.Stop()
	if r, _ := m.RunPoll(ctx, "regs"); r.Outcome != master.IOError {
		t.Errorf("%+v", r)
	}
	if err := s.Start(); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 80; i++ {
		if r, _ := m.RunPoll(ctx, "regs"); r.Outcome == master.OK {
			return
		}
		time.Sleep(100 * time.Millisecond)
	}
	t.Error("did not reconnect")
}

func TestPollingLogsValues(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	p := freePort(t)
	m, _ := pair(t, slave.Connection{Kind: "tcp", Mode: modbus.TCP, Host: "127.0.0.1", Port: p}, master.Connection{Kind: "tcp", Mode: modbus.TCP, Host: "127.0.0.1", Port: p})
	c := m.Config()
	c.Polls = c.Polls[:1]
	c.Polls[0].Enabled, c.Polls[0].IntervalMs, c.Polls[0].Name = true, 50, "Tank: level/1"
	c.Polls[0].Fields = map[string]master.Field{"0": {Name: "Level", Scale: 0.1, Unit: "m"}, "1": {Type: modbus.U32}}
	if err := m.SetConfig(c); err != nil {
		t.Fatal(err)
	}
	dir, err := m.StartLog()
	if err != nil {
		t.Fatal(err)
	}
	m.SetPolling(true)
	time.Sleep(525 * time.Millisecond)
	m.SetPolling(false)
	m.StopLog()
	b, err := os.ReadFile(filepath.Join(dir, "Tank_ level_1 regs.csv"))
	lines := strings.Split(strings.TrimSpace(string(b)), "\n")
	if err != nil || len(lines) < 9 || len(lines) > 13 || lines[0] != "time,status,response ms,0 Level (m),1,3,4,5,6" || !strings.HasSuffix(lines[1], ",1,1310750,40,50,65530,65529") {
		t.Errorf("%v %d lines\n%s", err, len(lines), b)
	}
}

func TestSignals(t *testing.T) {
	c := deviceConfig(slave.Connection{Kind: "tcp", Mode: modbus.TCP})
	c.Blocks = c.Blocks[:1]
	c.Blocks[0].Items[0].Signal = &slave.Signal{Kind: "ramp", Min: 0, Max: 1000, Period: 1}
	c.Blocks[0].Items[1] = slave.Item{Value: "1000", Signal: &slave.Signal{Kind: "noise", Pct: 10}}
	s, err := slave.New(c)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	app := slave.NewApp("t", "t", s)
	seen := map[string]bool{}
	for i := 0; i < 8; i++ {
		time.Sleep(110 * time.Millisecond)
		cells := app.State().(map[string]any)["cells"].(map[string]any)["regs"].([]slave.Cell)
		seen[cells[0].Value] = true
		if v := cells[1].Value; len(v) < 3 || v > "1100" && len(v) == 4 {
			t.Errorf("noise gave %s", v)
		}
	}
	if len(seen) < 5 {
		t.Errorf("ramp stood still: %v", seen)
	}
	if v := s.Config().Blocks[0].Items[1].Value; v != "1000" {
		t.Errorf("noise changed the base value to %s", v)
	}
}

func TestFindsSerialSettings(t *testing.T) {
	a, b := ports(t)
	m, _ := pair(t, slave.Connection{Kind: "serial", Mode: modbus.RTU, Serial: serialSet(a)}, master.Connection{Kind: "serial", Mode: modbus.RTU, Serial: serialSet(b)})
	q := master.ScanRequest{Kind: "serial", From: 4, To: 5, FC: 3, Timeout: 60, Bauds: []int{19200, 9600}}
	if err := m.StartScan(q); err == nil {
		t.Error("the search started while the port was in use")
	}
	m.Disconnect()
	if s := scan(t, m, q); len(s.Found) != 1 || s.Found[0].Unit != 5 || s.Found[0].Serial.Baud != 19200 {
		t.Errorf("%+v", s)
	}
}

// The slave must not take the echo of its own reply, or traffic between a
// master and another device, for requests.
func TestSlaveOnSharedBus(t *testing.T) {
	a, b := ports(t)
	c := slave.Connection{Kind: "serial", Mode: modbus.RTU, Serial: serialSet(a), Echo: true}
	s, err := slave.New(deviceConfig(c))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if err := s.Start(); err != nil {
		t.Fatal(err)
	}
	bus, err := link.OpenSerial(serialSet(b))
	if err != nil {
		t.Fatal(err)
	}
	defer bus.Close()
	send := func(unit uint16, pdu ...byte) {
		raw, _ := modbus.Encode(modbus.RTU, modbus.Frame{Unit: unit, PDU: pdu}, false)
		if err := bus.Write(raw); err != nil {
			t.Fatal(err)
		}
		time.Sleep(60 * time.Millisecond)
	}
	send(9, 3, 0, 0, 0, 1)  // master asks unit 9
	send(9, 3, 2, 0, 5)     // unit 9 answers
	send(9, 6, 0, 1, 0, 3)  // master writes to unit 9
	send(9, 6, 0, 1, 0, 3)  // unit 9 confirms
	send(1, 6, 0, 1, 0, 99) // master writes to us
	send(1, 6, 0, 1, 0, 99) // the adapter echoes our confirmation
	send(1, 3, 0, 1, 0, 1)  // master reads it back
	var replies, overheard int
	for _, e := range s.Log.Last(100) {
		if e.Dir == "tx" {
			replies++
		}
		if e.Dir == "rx" && e.Response {
			overheard++
		}
		if e.Bad {
			t.Errorf("flagged as damaged: %+v", e)
		}
	}
	if replies != 2 || overheard != 2 {
		t.Errorf("%d replies and %d overheard frames, want 2 and 2", replies, overheard)
	}
	if v := s.Config().Blocks[0].Items[1].Value; v != "99" {
		t.Errorf("value is %s", v)
	}
}
