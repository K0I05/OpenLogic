package integration

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/K0I05/OpenLogic/internal/master"
	"github.com/K0I05/OpenLogic/internal/modbus"
	"github.com/K0I05/OpenLogic/internal/slave"
)

func TestRegisterList(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	p := freePort(t)
	m, _ := pair(t, slave.Connection{Kind: "tcp", Mode: modbus.TCP, Host: "127.0.0.1", Port: p}, master.Connection{Kind: "tcp", Mode: modbus.TCP, Host: "127.0.0.1", Port: p})
	reg := func(id string, fc byte, addr string, ty modbus.Type) master.Register {
		return master.Register{ID: id, Label: "L" + id, FC: fc, Address: addr, Type: ty}
	}
	level := reg("a", 3, "1", modbus.U16)
	level.Scale, level.Unit = 0.1, "m"
	low := reg("d", 3, "200", modbus.F32)
	low.Order = modbus.CDAB
	list := master.Poll{ID: "list", Kind: master.ListKind, Name: "list", Unit: 1, Registers: []master.Register{
		reg("c", 1, "2", modbus.Bit), reg("b", 3, "0", modbus.U16), level, low, reg("e", 4, "1", modbus.U16), reg("f", 1, "9", modbus.Bit), reg("g", 3, "0", modbus.U32),
	}}
	run := func(want string, requests int) master.Result {
		t.Helper()
		c := m.Config()
		c.Polls = []master.Poll{list}
		if err := m.SetConfig(c); err != nil {
			t.Fatal(err)
		}
		m.ResetStats()
		r, err := m.RunPoll(context.Background(), "list")
		var got []string
		for _, row := range r.Rows {
			if row.Error != "" {
				got = append(got, "!"+row.Error)
			} else {
				got = append(got, row.Value)
			}
		}
		if err != nil || strings.Join(got, "|") != want || r.Stats.Sent != requests {
			t.Errorf("got %q in %d requests (%v), want %q in %d", strings.Join(got, "|"), r.Stats.Sent, err, want, requests)
		}
		return r
	}
	dir, err := m.StartLog()
	if err != nil {
		t.Fatal(err)
	}
	// Registers 0 and 1 share a request; the rest have gaps between them.
	if r := run("1|10|2|12.25|222|1|655380", 5); r.Outcome != master.OK {
		t.Errorf("%+v", r)
	}

	// Saving and loading the session keeps the list.
	b, err := json.Marshal(m.Config())
	if err != nil {
		t.Fatal(err)
	}
	if err := m.LoadJSON(b); err != nil || m.Config().Polls[0].Registers[2].Label != "La" {
		t.Errorf("%v %+v", err, m.Config().Polls)
	}

	// Register 7 does not exist, so 5 to 7 are refused and read one by one.
	list.Registers = []master.Register{reg("x", 3, "5", modbus.I16), reg("y", 3, "6", modbus.I16), reg("z", 3, "7", modbus.U16), reg("w", 3, "zz", modbus.U16)}
	r := run("-6|-7|!refused, code 2|!"+wrongAddress(t), 4)
	if r.Outcome == master.OK || !strings.HasPrefix(r.Message, "2 of 4 registers could not be read. L") {
		t.Errorf("%s %q", r.Outcome, r.Message)
	}

	// A changed type shows without another request; a changed address does not
	// keep the old value.
	c := m.Config()
	list.Registers[0].Type = modbus.U16
	list.Registers[1].Address = "4"
	c.Polls = []master.Poll{list}
	if err := m.SetConfig(c); err != nil {
		t.Fatal(err)
	}
	rows := master.NewApp("t", "t", m).State().(map[string]any)["results"].(map[string]master.Result)["list"].Rows
	if rows[0].Value != "65530" || rows[1].Value != "" || rows[1].Error != "" {
		t.Errorf("%+v", rows)
	}

	// A silent device is not asked for every register.
	list.Unit, list.Registers = 9, []master.Register{reg("a", 3, "0", modbus.U16), reg("b", 3, "2", modbus.U16), reg("c", 3, "4", modbus.U16)}
	if r := run("!no reply|!no reply|!not read", 2); r.Outcome != master.Timeout || len(r.Hints) == 0 {
		t.Errorf("%+v", r)
	}
	list.Unit, list.Registers = 1, nil
	run("", 0)

	m.StopLog()
	text, err := os.ReadFile(filepath.Join(dir, "list list.csv"))
	if err != nil || !strings.Contains(string(text), ",2 Lc,0 Lb,1 La (m),200 Ld,1 Le,9 Lf,0 Lg\n") || !strings.Contains(string(text), ",1,10,2,12.25,222,1,655380\n") {
		t.Errorf("%v\n%s", err, text)
	}
}

func wrongAddress(t *testing.T) string {
	_, err := modbus.ParseAddress("zz", modbus.Zero, 3)
	if err == nil {
		t.Fatal("zz is an address")
	}
	return err.Error()
}

func TestRegisterList32Bit(t *testing.T) {
	p := freePort(t)
	m, _ := pair(t, slave.Connection{Kind: "tcp", Mode: modbus.RTU, Host: "127.0.0.1", Port: p}, master.Connection{Kind: "tcp", Mode: modbus.RTU, Host: "127.0.0.1", Port: p})
	c := m.Config()
	c.Polls = []master.Poll{{ID: "list", Kind: master.ListKind, Unit: 1, Reg32: true, Registers: []master.Register{
		{ID: "a", FC: 3, Address: "7003", Type: modbus.F32}, {ID: "b", FC: 3, Address: "7002", Type: modbus.F32}, {ID: "c", FC: 3, Address: "7001", Type: modbus.U16}}}}
	if err := m.SetConfig(c); err != nil {
		t.Fatal(err)
	}
	r, err := m.RunPoll(context.Background(), "list")
	if err != nil || values(r) != "3.5 2.5 " || r.Rows[2].Error == "" || r.Stats.Sent != 1 {
		t.Errorf("%v %+v", err, r)
	}
}
