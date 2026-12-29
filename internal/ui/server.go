package ui

import (
	"context"
	"crypto/rand"
	"crypto/subtle"
	"embed"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"io/fs"
	"log"
	"net"
	"net/http"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"runtime"
	"syscall"
	"time"

	"github.com/K0I05/OpenLogic/internal/modbus"
	"github.com/K0I05/OpenLogic/internal/traffic"
)

//go:embed web
var web embed.FS

// Version is set at build time.
var Version = "dev"

// App is one of the programs.
type App struct {
	Name  string // window title
	Slug  string // used in file names
	Page  string // HTML file under web/
	Hub   *Hub
	Log   *traffic.Log
	State func() any                                                     // everything a window needs when it opens
	Calls map[string]func(ctx context.Context, body []byte) (any, error) // POST /api/<name>
	Save  func() any                                                     // configuration to store
	Load  func([]byte) error                                             // restores a configuration
	Stop  func()
}

// Call adapts a typed function to App.Calls.
func Call[T any](f func(context.Context, T) (any, error)) func(context.Context, []byte) (any, error) {
	return func(ctx context.Context, body []byte) (any, error) {
		var in T
		if len(body) > 0 {
			if err := json.Unmarshal(body, &in); err != nil {
				return nil, fmt.Errorf("the request could not be read: %w", err)
			}
		}
		return f(ctx, in)
	}
}

type server struct {
	app   *App
	token string
	hosts map[string]bool // nil when any Host header is allowed
}

func (s *server) allowed(r *http.Request) bool {
	// The Host check stops DNS rebinding; the token stops other local
	// programs and web pages.
	if s.hosts != nil {
		h, _, err := net.SplitHostPort(r.Host)
		if err != nil || !s.hosts[h] {
			return false
		}
	}
	t := r.Header.Get("X-Token")
	if t == "" {
		t = r.URL.Query().Get("t")
	}
	return subtle.ConstantTimeCompare([]byte(t), []byte(s.token)) == 1
}

func (s *server) handler() http.Handler {
	mux := http.NewServeMux()
	static, _ := fs.Sub(web, "web")
	files := http.FileServerFS(static)
	mux.HandleFunc("GET /", func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/" {
			files.ServeHTTP(w, r)
			return
		}
		if !s.allowed(r) {
			http.Error(w, "Open this page with the full link that the program printed, including the part after ?t=.", http.StatusForbidden)
			return
		}
		http.ServeFileFS(w, r, static, s.app.Page)
	})
	api := func(pattern string, f http.HandlerFunc) {
		mux.HandleFunc(pattern, func(w http.ResponseWriter, r *http.Request) {
			if !s.allowed(r) {
				http.Error(w, "forbidden", http.StatusForbidden)
				return
			}
			f(w, r)
		})
	}
	api("GET /api/events", s.events)
	api("GET /api/state", func(w http.ResponseWriter, r *http.Request) { reply(w, s.app.State(), nil) })
	api("GET /api/traffic.csv", func(w http.ResponseWriter, r *http.Request) {
		attach(w, s.app.Slug+"-traffic-"+time.Now().Format("20060102-150405")+".csv", "text/csv")
		if err := s.app.Log.WriteCSV(w); err != nil {
			log.Print(err)
		}
	})
	api("GET /api/config.json", func(w http.ResponseWriter, r *http.Request) {
		attach(w, s.app.Slug+".json", "application/json")
		e := json.NewEncoder(w)
		e.SetIndent("", "  ")
		_ = e.Encode(s.app.Save())
	})
	api("POST /api/{name}", func(w http.ResponseWriter, r *http.Request) {
		body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, 16<<20))
		if err != nil {
			reply(w, nil, err)
			return
		}
		switch name := r.PathValue("name"); name {
		case "clear-traffic":
			s.app.Log.Clear()
			reply(w, true, nil)
		case "explain":
			v, err := Call(func(_ context.Context, q struct{ Seq int64 }) (any, error) {
				e, ok := s.app.Log.Get(q.Seq)
				if !ok {
					return nil, errors.New("this entry is no longer in the history")
				}
				return modbus.Explain(e.Mode, e.Raw, e.Response, e.Wide), nil
			})(r.Context(), body)
			reply(w, v, err)
		default:
			f, ok := s.app.Calls[name]
			if !ok {
				http.NotFound(w, r)
				return
			}
			v, err := f(r.Context(), body)
			reply(w, v, err)
		}
	})
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h := w.Header()
		h.Set("Content-Security-Policy", "default-src 'self'; style-src 'self' 'unsafe-inline'; img-src 'self' data:; frame-ancestors 'none'; base-uri 'none'; form-action 'none'")
		h.Set("X-Content-Type-Options", "nosniff")
		h.Set("Referrer-Policy", "no-referrer")
		h.Set("Cache-Control", "no-store")
		mux.ServeHTTP(w, r)
	})
}

func attach(w http.ResponseWriter, name, kind string) {
	w.Header().Set("Content-Type", kind)
	w.Header().Set("Content-Disposition", `attachment; filename="`+name+`"`)
}

func reply(w http.ResponseWriter, v any, err error) {
	w.Header().Set("Content-Type", "application/json")
	if err != nil {
		w.WriteHeader(http.StatusUnprocessableEntity)
		_ = json.NewEncoder(w).Encode(map[string]string{"error": err.Error()})
		return
	}
	_ = json.NewEncoder(w).Encode(v)
}

func (s *server) events(w http.ResponseWriter, r *http.Request) {
	fl, ok := w.(http.Flusher)
	if !ok {
		http.Error(w, "streaming is not supported", http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "text/event-stream")
	c := s.app.Hub.join()
	defer s.app.Hub.leave(c)
	fmt.Fprint(w, "retry: 1000\n\n")
	fl.Flush()
	ping := time.NewTicker(10 * time.Second)
	defer ping.Stop()
	for {
		select {
		case <-r.Context().Done():
			return
		case <-ping.C:
			fmt.Fprint(w, ": ping\n\n")
		case m, ok := <-c:
			if !ok {
				return
			}
			fmt.Fprintf(w, "data: %s\n\n", m)
		}
		fl.Flush()
	}
}

// Run parses the command line, serves the interface and blocks until the
// program ends.
func (a *App) Run() {
	listen := flag.String("listen", "127.0.0.1:0", "address of the interface; use 0.0.0.0:8502 to reach it from another computer")
	token := flag.String("token", "", "access token for the interface (random when empty)")
	headless := flag.Bool("headless", false, "do not open a window, and keep running when all windows are closed")
	config := flag.String("config", "", "configuration file to load instead of the last session")
	version := flag.Bool("version", false, "print the version and exit")
	flag.Parse()
	if *version {
		fmt.Println(a.Name, Version)
		return
	}
	if *token == "" {
		b := make([]byte, 16)
		if _, err := rand.Read(b); err != nil {
			log.Fatal(err)
		}
		*token = hex.EncodeToString(b)
	}
	store := a.storePath()
	if *config != "" {
		b, err := os.ReadFile(*config)
		if err == nil {
			err = a.Load(b)
		}
		if err != nil {
			log.Fatalf("cannot load %s: %v", *config, err)
		}
	} else if b, err := os.ReadFile(store); err == nil {
		if err := a.Load(b); err != nil {
			log.Printf("the last session could not be restored: %v", err)
		}
	}
	l, err := net.Listen("tcp", *listen)
	if err != nil {
		log.Fatal(err)
	}
	s := &server{app: a, token: *token}
	at := l.Addr().(*net.TCPAddr)
	host := at.IP.String()
	if at.IP.IsLoopback() {
		s.hosts = map[string]bool{"127.0.0.1": true, "localhost": true, "::1": true}
	} else if at.IP.IsUnspecified() {
		host = "localhost"
	}
	url := fmt.Sprintf("http://%s/?t=%s", net.JoinHostPort(host, fmt.Sprint(at.Port)), *token)
	fmt.Printf("%s %s\nInterface: %s\n", a.Name, Version, url)
	go func() { log.Fatal((&http.Server{Handler: s.handler(), ReadHeaderTimeout: 10 * time.Second}).Serve(l)) }()
	if !*headless {
		if err := openWindow(url); err != nil {
			fmt.Println("Open the link above in a browser.")
		}
	}
	sig := make(chan os.Signal, 1)
	signal.Notify(sig, os.Interrupt, syscall.SIGTERM)
	saved := ""
	save := func() {
		b, err := json.MarshalIndent(a.Save(), "", "  ")
		if err != nil || string(b) == saved {
			return
		}
		if err := writeFile(store, b); err != nil {
			log.Printf("the session could not be saved: %v", err)
			return
		}
		saved = string(b)
	}
	tick := time.NewTicker(2 * time.Second)
	for {
		select {
		case <-tick.C:
			save()
			if *headless || !a.Hub.abandoned(20*time.Second) {
				continue
			}
		case <-sig:
		}
		save()
		a.Stop()
		return
	}
}

func (a *App) storePath() string {
	dir, err := os.UserConfigDir()
	if err != nil {
		dir = os.TempDir()
	}
	return filepath.Join(dir, "OpenLogic", a.Slug+".json")
}

func writeFile(path string, b []byte) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, b, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}

// openWindow shows url in its own window when a Chromium-based browser is
// installed, and in the default browser otherwise.
func openWindow(url string) error {
	var browsers []string
	if runtime.GOOS == "windows" {
		for _, root := range []string{os.Getenv("ProgramFiles(x86)"), os.Getenv("ProgramFiles"), os.Getenv("LocalAppData")} {
			if root != "" {
				browsers = append(browsers, filepath.Join(root, `Microsoft\Edge\Application\msedge.exe`), filepath.Join(root, `Google\Chrome\Application\chrome.exe`))
			}
		}
	} else {
		if os.Getenv("DISPLAY") == "" && os.Getenv("WAYLAND_DISPLAY") == "" {
			return errors.New("no desktop session")
		}
		browsers = []string{"google-chrome", "google-chrome-stable", "chromium", "chromium-browser", "microsoft-edge", "brave-browser"}
	}
	for _, b := range browsers {
		if p, err := exec.LookPath(b); err == nil {
			if start(p, "--app="+url, "--window-size=1360,880") == nil {
				return nil
			}
		}
	}
	if runtime.GOOS == "windows" {
		return start("rundll32", "url.dll,FileProtocolHandler", url)
	}
	return start("xdg-open", url)
}

func start(name string, args ...string) error {
	c := exec.Command(name, args...)
	if err := c.Start(); err != nil {
		return err
	}
	go func() { _ = c.Wait() }()
	return nil
}

// DocumentsDir returns the folder for logs, creating it when needed.
func DocumentsDir(sub string) (string, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return "", err
	}
	dir := filepath.Join(home, "OpenLogic", sub)
	{
		d := filepath.Join(home, "Documents")
		if st, err := os.Stat(d); err == nil && st.IsDir() {
			dir = filepath.Join(d, "OpenLogic", sub)
		}
	}
	return dir, os.MkdirAll(dir, 0o755)
}
