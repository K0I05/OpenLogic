package master

import (
	"context"
	"errors"

	"github.com/K0I05/OpenLogic/internal/link"
	"github.com/K0I05/OpenLogic/internal/modbus"
	"github.com/K0I05/OpenLogic/internal/ui"
)

func starter(app string, c Connection) Config {
	c.TimeoutMs, c.Retries, c.Reconnect = 1000, 0, true
	return Config{Version: 1, App: app, Connection: c, Notation: modbus.Zero, Polls: []Poll{{
		ID: "p1", Name: "Holding registers", Unit: 1, FC: 3, Address: "0", Count: 10,
		Order: modbus.ABCD, Type: modbus.U16, IntervalMs: 1000, Enabled: true,
	}}}
}

// Main runs the TCP client or the serial master.
func Main(name, slug, kind string) {
	c := Connection{Kind: kind, Mode: modbus.TCP, Host: "192.168.1.10", Port: 502}
	if kind == "serial" {
		c.Mode = modbus.RTU
		c.Host, c.Port = "", 0
	}
	c.Serial = link.Serial{Baud: 9600, DataBits: 8, Parity: "none", StopBits: "1"}
	NewApp(name, slug, New(starter(slug, c))).Run()
}

// NewApp connects an engine to the interface.
func NewApp(name, slug string, e *Engine) *ui.App {
	type none struct{}
	type on struct {
		On bool `json:"on"`
	}
	type byID struct {
		ID string `json:"id"`
	}
	type unit struct {
		Unit int `json:"unit"`
	}
	done := func(f func()) func(context.Context, none) (any, error) {
		return func(context.Context, none) (any, error) { f(); return true, nil }
	}
	return &ui.App{
		Name: name, Slug: slug, Page: "master.html", Hub: e.Hub, Log: e.Log, Stop: e.Close,
		State: func() any {
			e.mu.Lock()
			defer e.mu.Unlock()
			res := map[string]Result{}
			for id, r := range e.results {
				res[id] = *r
			}
			return map[string]any{"name": name, "version": ui.Version, "config": e.cfg, "status": e.st, "scan": e.found,
				"results": res, "traffic": e.Log.Last(500), "ports": link.Ports()}
		},
		Save: func() any { return e.Config() },
		Load: e.LoadJSON,
		Calls: map[string]func(context.Context, []byte) (any, error){
			"config":     ui.Call(func(_ context.Context, c Config) (any, error) { c.App = slug; return true, e.SetConfig(c) }),
			"load":       func(_ context.Context, b []byte) (any, error) { return true, e.LoadJSON(b) },
			"connect":    ui.Call(done(e.Connect)),
			"disconnect": ui.Call(done(e.Disconnect)),
			"polling":    ui.Call(func(_ context.Context, q on) (any, error) { e.SetPolling(q.On); return true, nil }),
			"unlock": ui.Call(func(_ context.Context, q on) (any, error) {
				e.setStatus(func(s *Status) { s.Unlock = q.On })
				return true, nil
			}),
			"export-list": ui.Call(func(_ context.Context, q byID) (any, error) {
				c := e.Config()
				for _, p := range c.Polls {
					if p.ID == q.ID && p.Kind == ListKind {
						return ListCSV(p, c.Notation)
					}
				}
				return nil, errors.New("this list no longer exists")
			}),
			"import-list": ui.Call(func(_ context.Context, q struct{ Text string }) (any, error) {
				return ParseListCSV(q.Text, e.Config().Notation)
			}),
			"send":        ui.Call(func(ctx context.Context, q byID) (any, error) { return e.RunPoll(ctx, q.ID) }),
			"write":       ui.Call(func(ctx context.Context, q WriteRequest) (any, error) { return e.Write(ctx, q) }),
			"raw":         ui.Call(func(ctx context.Context, q RawRequest) (any, error) { return e.Raw(ctx, q) }),
			"identify":    ui.Call(func(ctx context.Context, q unit) (any, error) { return e.Identify(ctx, q.Unit) }),
			"scan":        ui.Call(func(_ context.Context, q ScanRequest) (any, error) { return true, e.StartScan(q) }),
			"stop-scan":   ui.Call(done(e.StopScan)),
			"reset-stats": ui.Call(done(e.ResetStats)),
			"start-log":   ui.Call(func(context.Context, none) (any, error) { return e.StartLog() }),
			"stop-log":    ui.Call(done(e.StopLog)),
			"ports":       ui.Call(func(context.Context, none) (any, error) { return link.Ports(), nil }),
		},
	}
}
