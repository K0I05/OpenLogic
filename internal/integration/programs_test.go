package integration

import (
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

// The finished programs start, protect their interface and serve every file
// that the page needs.
func TestProgramsStart(t *testing.T) {
	dir := t.TempDir()
	if out, err := exec.Command("go", "build", "-o", dir+string(filepath.Separator), "../../cmd/...").CombinedOutput(); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	for _, name := range []string{"olm-tcp-client", "olm-serial-master", "olm-serial-slave"} {
		t.Run(name, func(t *testing.T) {
			exe := filepath.Join(dir, name)
			if runtime.GOOS == "windows" {
				exe += ".exe"
			}
			at := fmt.Sprintf("127.0.0.1:%d", freePort(t))
			home := t.TempDir()
			c := exec.Command(exe, "-headless", "-token", "secret", "-listen", at)
			c.Env = append(os.Environ(), "HOME="+home, "XDG_CONFIG_HOME="+home, "APPDATA="+home)
			if err := c.Start(); err != nil {
				t.Fatal(err)
			}
			defer func() { c.Process.Kill(); c.Wait() }()
			get := func(path string) (int, string) {
				for i := 0; ; i++ {
					r, err := http.Get("http://" + at + path)
					if err != nil {
						if i > 100 {
							t.Fatal(err)
						}
						time.Sleep(50 * time.Millisecond)
						continue
					}
					defer r.Body.Close()
					b, _ := io.ReadAll(r.Body)
					return r.StatusCode, string(b)
				}
			}
			if code, body := get("/api/state?t=secret"); code != 200 || !strings.Contains(body, `"app":"`+name+`"`) || !strings.Contains(body, `"ports":[`) {
				t.Errorf("state: %d %.200s", code, body)
			}
			if code, _ := get("/api/state"); code != 403 {
				t.Errorf("the state is open without a token: %d", code)
			}
			if code, body := get("/?t=secret"); code != 200 || !strings.Contains(body, "<script") {
				t.Errorf("page: %d", code)
			}
			for _, f := range []string{"/common.js", "/master.js", "/slave.js", "/style.css", "/b612-latin-400-normal.woff2"} {
				if code, _ := get(f); code != 200 {
					t.Errorf("%s: %d", f, code)
				}
			}
		})
	}
}
