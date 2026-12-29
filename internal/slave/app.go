package slave

import (
	"context"
	"log"

	"github.com/K0I05/OpenLogic/internal/link"
	"github.com/K0I05/OpenLogic/internal/modbus"
	"github.com/K0I05/OpenLogic/internal/ui"
)

func starter(slug string) Config {
	regs := make([]Item, 10)
	for i := range regs {
		regs[i].Value = "0"
	}
	coils := append([]Item{}, regs[:8]...)
	return Config{
		Version: 1, App: slug, Units: "1", Notation: modbus.Zero,
		Connection: Connection{Kind: "serial", Mode: modbus.RTU, Port: 502, Serial: link.Serial{Baud: 9600, DataBits: 8, Parity: "none", StopBits: "1"}},
		Identity:   Identity{Vendor: "OpenLogic", Product: "Simulated slave", Revision: "1.0"},
		Faults:     Faults{Code: 6},
		Blocks: []Block{
			{ID: "b1", Name: "Holding registers", Enabled: true, FC: 3, Address: "0", Order: modbus.ABCD, Type: modbus.U16, Items: regs},
			{ID: "b2", Name: "Coils", Enabled: true, FC: 1, Address: "0", Order: modbus.ABCD, Type: modbus.Bit, Items: coils},
		},
	}
}

// Main runs the slave.
func Main(name, slug string) {
	e, err := New(starter(slug))
	if err != nil {
		log.Fatal(err)
	}
	NewApp(name, slug, e).Run()
}

// NewApp connects an engine to the interface.
func NewApp(name, slug string, e *Engine) *ui.App {
	type none struct{}
	type value struct {
		Block string `json:"block"`
		Item  int    `json:"item"`
		Value string `json:"value"`
	}
	return &ui.App{
		Name: name, Slug: slug, Page: "slave.html", Hub: e.Hub, Log: e.Log, Stop: e.Close,
		State: func() any {
			e.mu.Lock()
			defer e.mu.Unlock()
			cells := map[string]any{}
			for _, m := range e.dev.blocks {
				cells[m.ID] = e.cells(m)["cells"]
			}
			return map[string]any{"name": name, "version": ui.Version, "config": e.snapshot(), "status": e.st, "cells": cells,
				"last": e.last, "count": e.count, "traffic": e.Log.Last(500), "ports": link.Ports()}
		},
		Save: func() any { return e.Config() },
		Load: e.LoadJSON,
		Calls: map[string]func(context.Context, []byte) (any, error){
			"config":      ui.Call(func(_ context.Context, c Config) (any, error) { c.App = slug; return true, e.SetConfig(c) }),
			"load":        func(_ context.Context, b []byte) (any, error) { return true, e.LoadJSON(b) },
			"start":       ui.Call(func(context.Context, none) (any, error) { return true, e.Start() }),
			"stop":        ui.Call(func(context.Context, none) (any, error) { e.Stop(); return true, nil }),
			"value":       ui.Call(func(_ context.Context, v value) (any, error) { return true, e.SetValue(v.Block, v.Item, v.Value) }),
			"reset-stats": ui.Call(func(context.Context, none) (any, error) { e.Reset(); return true, nil }),
			"ports":       ui.Call(func(context.Context, none) (any, error) { return link.Ports(), nil }),
		},
	}
}
