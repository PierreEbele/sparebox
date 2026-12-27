package window

import (
	"bufio"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/PierreEbele/sparebox/internal/worker"
)

const evil = `<img src=x onerror=alert(1)>`

func home(t *testing.T) string {
	t.Helper()
	d := t.TempDir()
	t.Setenv("SPAREBOX_HOME", d)
	w := filepath.Join(d, "worker")
	os.MkdirAll(w, 0o700)
	c := worker.Defaults()
	c.Name, c.Hub, c.Instance, c.Engine, c.CPUs, c.MemoryMB = "pc", "me@hub", "0123456789", "podman", 1, 512
	if err := c.Save(); err != nil {
		t.Fatal(err)
	}
	s, _ := json.Marshal(worker.Status{PID: os.Getpid(), Connected: true, Jobs: []worker.Current{{Ref: "a.1", Command: evil, Phase: "computing"}}})
	os.WriteFile(filepath.Join(w, "status.json"), s, 0o600)
	return w
}

type client struct {
	t    *testing.T
	url  string
	key  string
	edit func(*http.Request)
}

func (c client) post(path, body string) (int, string) {
	c.t.Helper()
	r, _ := http.NewRequest("POST", c.url+path, strings.NewReader(body))
	r.Header.Set("Content-Type", "application/json")
	r.Header.Set("X-Sparebox-Key", c.key)
	if c.edit != nil {
		c.edit(r)
	}
	a, err := http.DefaultClient.Do(r)
	if err != nil {
		c.t.Fatal(err)
	}
	defer a.Body.Close()
	b, _ := io.ReadAll(a.Body)
	return a.StatusCode, string(b)
}

func serve(t *testing.T) (*server, client) {
	h := httptest.NewUnstartedServer(nil)
	quit := time.AfterFunc(time.Hour, func() {})
	s := newServer(h.Listener.Addr().String(), quit, NewWatcher())
	h.Config.Handler = s
	h.Start()
	t.Cleanup(h.Close)
	return s, client{t: t, url: h.URL}
}

func TestDoor(t *testing.T) {
	w := home(t)
	s, c := serve(t)
	pause := `{"action":"pause"}`
	paused := func() bool { _, err := os.Stat(filepath.Join(w, "paused")); return err == nil }

	for _, k := range []string{"", "wrong", s.token} {
		c.key = k
		for _, p := range []string{"/api/do", "/api/state"} {
			if code, _ := c.post(p, pause); code != http.StatusForbidden {
				t.Errorf("key %q on %s: %d", k, p, code)
			}
		}
	}
	for _, tok := range []string{"", "wrong"} {
		if code, _ := c.post("/api/enter", `{"token":"`+tok+`"}`); code != http.StatusForbidden {
			t.Errorf("token %q accepted", tok)
		}
	}
	token := s.token
	code, b := c.post("/api/enter", `{"token":"`+token+`"}`)
	var got struct{ Key string }
	json.Unmarshal([]byte(b), &got)
	if code != 200 || got.Key == "" {
		t.Fatal(code, b)
	}
	if code, _ := c.post("/api/enter", `{"token":"`+token+`"}`); code != http.StatusForbidden {
		t.Error("the link works twice")
	}
	c.key = got.Key

	// Even with the right key, not from another site, nor under another name.
	for what, edit := range map[string]func(*http.Request){
		"other origin":     func(r *http.Request) { r.Header.Set("Origin", "https://evil.example") },
		"null origin":      func(r *http.Request) { r.Header.Set("Origin", "null") },
		"other local port": func(r *http.Request) { r.Header.Set("Origin", "http://127.0.0.1:1") },
		"cross-site":       func(r *http.Request) { r.Header.Set("Sec-Fetch-Site", "cross-site") },
		"same-site":        func(r *http.Request) { r.Header.Set("Sec-Fetch-Site", "same-site") },
		"foreign name":     func(r *http.Request) { r.Host = "evil.example" },
		"localhost":        func(r *http.Request) { r.Host = strings.Replace(s.host, "127.0.0.1", "localhost", 1) },
		"simple form":      func(r *http.Request) { r.Header.Set("Content-Type", "text/plain") },
		"GET":              func(r *http.Request) { r.Method = "GET" },
	} {
		c.edit = edit
		if code, _ := c.post("/api/do", pause); code != http.StatusForbidden {
			t.Errorf("%s: %d", what, code)
		}
	}
	if paused() {
		t.Fatal("a refused request had an effect")
	}
	c.edit = func(r *http.Request) { r.Header.Set("Origin", c.url); r.Header.Set("Sec-Fetch-Site", "same-origin") }
	if code, b := c.post("/api/do", pause); code != 200 || !paused() {
		t.Error("the owner is refused:", code, b)
	}
}

func TestOrders(t *testing.T) {
	w := home(t)
	s, c := serve(t)
	c.key = s.key
	for _, bad := range []string{`{"action":"settings","cpus":0,"memory_mb":512}`, `{"action":"settings","cpus":9999,"memory_mb":512}`,
		`{"action":"settings","cpus":1,"memory_mb":-1}`, `{"action":"stop","ref":"../config.json"}`, `{"action":"stop","ref":"b.1"}`, `{"action":"rm"}`} {
		if code, _ := c.post("/api/do", bad); code != http.StatusConflict {
			t.Errorf("%s: %d", bad, code)
		}
	}
	if code, b := c.post("/api/do", `{"action":"settings","cpus":0.5,"memory_mb":256}`); code != 200 {
		t.Error(b)
	}
	if n, err := worker.Load(); err != nil || n.CPUs != 0.5 || n.MemoryMB != 256 || n.Hub != "me@hub" {
		t.Error("settings:", n, err)
	}
	c.post("/api/do", `{"action":"stop","ref":"a.1"}`)
	if _, err := os.Stat(filepath.Join(w, "stop", "a.1")); err != nil {
		t.Error("not stopped:", err)
	}
}

func TestPage(t *testing.T) {
	home(t)
	s, c := serve(t)
	for p, want := range map[string]int{"/": 200, "/app.js": 200, "/style.css": 200, "/icon.svg": 200, "/window.go": 404, "/web/": 404, "/../window.go": 404} {
		r, err := http.Get(c.url + p)
		if err != nil {
			t.Fatal(err)
		}
		b, _ := io.ReadAll(r.Body)
		r.Body.Close()
		if r.StatusCode != want {
			t.Errorf("%s: %d", p, r.StatusCode)
		}
		if strings.Contains(string(b), s.key) || strings.Contains(string(b), s.token) {
			t.Errorf("%s gives the key away", p)
		}
		if csp := r.Header.Get("Content-Security-Policy"); !strings.Contains(csp, "default-src 'none'") || strings.Contains(csp, "unsafe") {
			t.Errorf("%s: policy %q", p, csp)
		}
		if t2 := strings.ReplaceAll(string(b), "http://www.w3.org/2000/svg", ""); strings.Contains(t2, "http://") || strings.Contains(t2, "https://") {
			t.Errorf("%s loads something from outside", p)
		}
		for _, x := range []string{"innerHTML", "outerHTML", "insertAdjacentHTML", "document.write", "eval("} {
			if strings.Contains(string(b), x) {
				t.Errorf("%s uses %s", p, x)
			}
		}
	}
}

func TestStateAndClosing(t *testing.T) {
	home(t)
	t.Setenv("LC_ALL", "fr_FR.UTF-8")
	link := make(chan string, 1)
	done := make(chan error, 1)
	go func() {
		done <- Page(context.Background(), NewWatcher(), func(u string) error { link <- u; return nil })
	}()
	url, token, _ := strings.Cut(<-link, "/#")
	if !strings.HasPrefix(url, "http://127.0.0.1:") {
		t.Fatal(url)
	}
	c := client{t: t, url: url}
	_, b := c.post("/api/enter", `{"token":"`+token+`"}`)
	var k struct{ Key string }
	json.Unmarshal([]byte(b), &k)
	ctx, leave := context.WithCancel(context.Background())
	r, _ := http.NewRequestWithContext(ctx, "POST", url+"/api/state", strings.NewReader("{}"))
	r.Header.Set("Content-Type", "application/json")
	r.Header.Set("X-Sparebox-Key", k.Key)
	a, err := http.DefaultClient.Do(r)
	if err != nil {
		t.Fatal(err)
	}
	l, _ := bufio.NewReader(a.Body).ReadBytes('\n')
	var st State
	if err := json.Unmarshal(l, &st); err != nil || st.Lang != "fr" || st.State != "ready" || len(st.Jobs) != 1 || st.Jobs[0].Command != evil {
		t.Errorf("%v %s", err, l)
	}
	if strings.Contains(string(l), "<img") {
		t.Error("the answer could be read as a page")
	}
	leave()
	a.Body.Close()
	select {
	case err := <-done:
		if err != nil {
			t.Error(err)
		}
	case <-time.After(lastVisit + 5*time.Second):
		t.Error("still running after the window was closed")
	}
}

func needNative(t *testing.T) {
	t.Helper()
	if exec.Command("python3", "-I", "-c", "import PySide6.QtWidgets").Run() != nil {
		t.Skip("PySide6 is missing")
	}
	t.Setenv("QT_QPA_PLATFORM", "offscreen") // drawn without a screen
}

func TestNative(t *testing.T) {
	needNative(t)
	home(t)
	p := NewPanel(NewWatcher())
	defer p.Stop()
	if err := p.Warm(); err != nil {
		t.Fatal(err)
	}
	x := p.proc
	for i := range 3 { // the same process is shown again
		ctx, stop := context.WithTimeout(context.Background(), 700*time.Millisecond)
		t0 := time.Now()
		if err := p.show(ctx); err != nil || time.Since(t0) < 600*time.Millisecond {
			t.Error(i, "did not stay:", err)
		}
		stop()
	}
	if p.proc != x || x.n != 3 {
		t.Error("another process was started")
	}
	x.kill() // it comes back after a crash
	<-x.gone
	ctx, stop := context.WithTimeout(context.Background(), 2*time.Second)
	defer stop()
	if err := p.show(ctx); err != nil || p.proc == x {
		t.Error("not started again:", err)
	}
	p.Stop()
	t.Setenv("QT_QPA_PLATFORM", "nothing")
	if err := p.show(context.Background()); err != errNoNative {
		t.Error("without a screen:", err)
	}
}

// Clicks in the real window, and looks at what changes on the machine.
func TestNativeButtons(t *testing.T) {
	needNative(t)
	py, _ := exec.LookPath("python3")
	w := home(t)
	bin := t.TempDir()
	clicks := `
def clicks():
    assert window.rows["a.1"].text.textFormat() == Qt.PlainText
    window.pause.click()
    window.rows["a.1"].stop.click()
    assert window.rows["a.1"].stop.text() in ("Sure?", "Sûr ?")
    window.rows["a.1"].stop.click()
    window.see_set.click()
    window.sliders["memory"][1].setValue(2)
    window.save.click()
    QTimer.singleShot(700, window.close)
QTimer.singleShot(700, clicks)
bell = `
	script := "#!" + py + " -I\nsrc = open('/dev/fd/3').read()\nexec(src.replace('\\nbell = ', '''" + clicks + "''', 1))\n"
	if err := os.WriteFile(filepath.Join(bin, "python3"), []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+":"+os.Getenv("PATH"))
	p := NewPanel(NewWatcher())
	defer p.Stop()
	ctx, stop := context.WithTimeout(context.Background(), 15*time.Second)
	defer stop()
	if err := p.show(ctx); err != nil || ctx.Err() != nil {
		t.Fatal("the window did not close with its own button:", err, ctx.Err())
	}
	for _, f := range []string{"paused", "stop/a.1"} {
		if _, err := os.Stat(filepath.Join(w, f)); err != nil {
			t.Error(err)
		}
	}
	if c, err := worker.Load(); err != nil || c.MemoryMB != 2048 || c.CPUs != 1 {
		t.Error("settings:", c, err)
	}
}
