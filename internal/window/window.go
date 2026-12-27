// Package window is a small control panel for the owner of a machine. It is a local page, served only
// while it is open.
//
// Any web site can try to talk to a local server, so: it listens on 127.0.0.1 with a random port, the
// link holds a token that works once, every request needs a key kept in the memory of the page, and
// requests that come from another site or under another name are refused.
package window

import (
	"context"
	"crypto/rand"
	"crypto/subtle"
	"embed"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"net"
	"net/http"
	"os"
	"os/exec"
	"runtime"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/PierreEbele/sparebox/internal/engine"
	"github.com/PierreEbele/sparebox/internal/worker"
)

//go:embed web
var web embed.FS

const (
	firstVisit = time.Minute     // the page must open within this time
	lastVisit  = 8 * time.Second // after closing it, or while it reloads
)

func secret() string {
	b := make([]byte, 32)
	rand.Read(b)
	return base64.RawURLEncoding.EncodeToString(b)
}

// French tells whether the system speaks French.
func French() bool {
	for _, k := range []string{"LC_ALL", "LC_MESSAGES", "LANG"} {
		if v := os.Getenv(k); v != "" {
			return strings.HasPrefix(v, "fr")
		}
	}
	return false
}

type server struct {
	host  string
	mu    sync.Mutex
	token string // empty once used
	key   string
	open  int
	quit  *time.Timer
	card  bool
	first map[string]sample // two looks are needed to tell how much processor is used
}

func newServer(host string, quit *time.Timer) *server {
	s := &server{host: host, token: secret(), key: secret(), quit: quit, card: engine.HasNvidia()}
	_, s.first, _ = s.look(nil)
	return s
}

// Run opens the window and returns once it is closed.
func Run(ctx context.Context, open func(url string) error) error {
	if _, err := worker.Load(); err != nil {
		return err
	}
	l, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		return err
	}
	ctx, stop := context.WithCancel(ctx)
	defer stop()
	s := newServer(l.Addr().String(), time.AfterFunc(firstVisit, stop))
	h := &http.Server{Handler: s, ReadHeaderTimeout: 5 * time.Second, IdleTimeout: 30 * time.Second, MaxHeaderBytes: 16 << 10,
		BaseContext: func(net.Listener) context.Context { return ctx }}
	go h.Serve(l)
	defer h.Close()
	// What follows # is never sent over the network, nor to another site.
	if err := open("http://" + s.host + "/#" + s.token); err != nil {
		return err
	}
	<-ctx.Done()
	return nil
}

func same(a, b string) bool { return a != "" && subtle.ConstantTimeCompare([]byte(a), []byte(b)) == 1 }

func (s *server) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	h := w.Header()
	h.Set("Content-Security-Policy", "default-src 'none'; script-src 'self'; style-src 'self'; img-src 'self'; connect-src 'self'; base-uri 'none'; form-action 'none'; frame-ancestors 'none'")
	h.Set("X-Content-Type-Options", "nosniff")
	h.Set("X-Frame-Options", "DENY")
	h.Set("Referrer-Policy", "no-referrer")
	h.Set("Cross-Origin-Resource-Policy", "same-origin")
	h.Set("Cross-Origin-Opener-Policy", "same-origin")
	h.Set("Cache-Control", "no-store")
	refuse := func() { http.Error(w, "refused", http.StatusForbidden) }
	if r.Host != s.host { // a foreign name that points to this machine
		refuse()
		return
	}
	if o := r.Header.Get("Origin"); o != "" && o != "http://"+s.host {
		refuse()
		return
	}
	if f := r.Header.Get("Sec-Fetch-Site"); f != "" && f != "same-origin" && f != "none" {
		refuse()
		return
	}
	if !strings.HasPrefix(r.URL.Path, "/api/") {
		name := map[string]string{"/": "index.html", "/app.js": "app.js", "/style.css": "style.css", "/icon.svg": "icon.svg"}[r.URL.Path]
		if name == "" || r.Method != http.MethodGet {
			http.NotFound(w, r)
			return
		}
		http.ServeFileFS(w, r, web, "web/"+name) // nothing private in there
		return
	}
	if r.Method != http.MethodPost || r.Header.Get("Content-Type") != "application/json" {
		refuse()
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, 4<<10)
	if r.URL.Path == "/api/enter" {
		var q struct{ Token string }
		err := json.NewDecoder(r.Body).Decode(&q)
		s.mu.Lock()
		ok := err == nil && same(q.Token, s.token)
		if ok {
			s.token = ""
		}
		s.mu.Unlock()
		if !ok {
			refuse()
			return
		}
		reply(w, map[string]any{"key": s.key})
		return
	}
	if !same(r.Header.Get("X-Sparebox-Key"), s.key) {
		refuse()
		return
	}
	switch r.URL.Path {
	case "/api/state":
		s.stream(w, r)
	case "/api/do":
		var q order
		if err := json.NewDecoder(r.Body).Decode(&q); err != nil {
			http.Error(w, "bad request", http.StatusBadRequest)
			return
		}
		if err := q.run(s.card); err != nil {
			w.WriteHeader(http.StatusConflict)
			reply(w, map[string]any{"error": err.Error()})
			return
		}
		reply(w, map[string]any{})
	default:
		http.NotFound(w, r)
	}
}

func reply(w http.ResponseWriter, v any) {
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(v)
}

type order struct {
	Action   string
	Ref      string
	CPUs     float64 `json:"cpus"`
	MemoryMB int64   `json:"memory_mb"`
	GPU      bool    `json:"gpu"`
}

func (q order) run(card bool) error {
	switch q.Action {
	case "on":
		return worker.On()
	case "off":
		return worker.Off()
	case "pause", "resume":
		return worker.SetFlag("paused", q.Action == "pause")
	case "stop":
		return worker.Stop(q.Ref)
	case "settings":
		c, err := worker.Load()
		if err != nil {
			return err
		}
		if q.GPU && !card {
			return errors.New("no usable NVIDIA card here")
		}
		if math.IsNaN(q.CPUs) {
			return errors.New("cpus: not a number")
		}
		c.CPUs, c.MemoryMB, c.GPU = q.CPUs, q.MemoryMB, q.GPU
		return c.Save()
	}
	return errors.New("unknown action")
}

type job struct {
	Ref      string  `json:"ref"`
	Command  string  `json:"command"`
	Phase    string  `json:"phase"`
	Since    int64   `json:"since"`
	GPU      bool    `json:"gpu"`
	CPUs     float64 `json:"cpus"`
	MemoryMB int64   `json:"memory_mb"`
	UsedCPU  float64 `json:"used_cpu"`
	UsedMB   int64   `json:"used_mb"`
}

type state struct {
	Lang     string        `json:"lang"`
	Name     string        `json:"name"`
	Now      int64         `json:"now"`
	State    string        `json:"state"` // off, stopped, looking, paused, ready
	Paused   string        `json:"paused"`
	ByOwner  bool          `json:"by_owner"`
	Jobs     []job         `json:"jobs"`
	Recent   []worker.Past `json:"recent"`
	CPUs     float64       `json:"cpus"`
	MemoryMB int64         `json:"memory_mb"`
	GPU      bool          `json:"gpu"`
	MaxCPUs  int           `json:"max_cpus"`
	MaxMB    int64         `json:"max_mb"`
	Card     bool          `json:"card"`
}

type sample struct {
	cpu float64
	at  time.Time
}

func (s *server) look(before map[string]sample) (*state, map[string]sample, error) {
	c, err := worker.Load()
	if err != nil {
		return nil, nil, err
	}
	st := &state{Lang: "en", Name: c.Name, Now: time.Now().Unix(), State: "ready", ByOwner: worker.Flag("paused"), Jobs: []job{},
		CPUs: c.CPUs, MemoryMB: c.MemoryMB, GPU: c.GPU, MaxCPUs: runtime.NumCPU(), MaxMB: worker.TotalMB(), Card: s.card}
	if French() {
		st.Lang = "fr"
	}
	h := worker.History()
	st.Recent = h[:min(len(h), 6)]
	after := map[string]sample{}
	r := worker.ReadStatus()
	switch {
	case worker.Flag("off"):
		st.State = "off"
	case r == nil:
		st.State = "stopped"
	case !r.Connected:
		st.State = "looking"
	case st.ByOwner:
		st.State = "paused"
	case r.Paused != "" && r.Paused != "paused by its owner":
		st.State, st.Paused = "paused", r.Paused
	}
	if r != nil {
		for _, j := range r.Jobs {
			cpu, mb := j.Usage()
			now := sample{cpu, time.Now()}
			x := job{Ref: j.Ref, Command: j.Command, Phase: j.Phase, Since: j.Since, GPU: j.GPU, CPUs: j.CPUs, MemoryMB: j.MemoryMB, UsedMB: mb}
			if old, ok := before[j.Ref]; ok && cpu >= old.cpu {
				x.UsedCPU = math.Round((cpu-old.cpu)/now.at.Sub(old.at).Seconds()*10) / 10
			}
			after[j.Ref] = now
			st.Jobs = append(st.Jobs, x)
		}
	}
	return st, after, nil
}

// stream sends the state every second and a half. The window is open as long as it lasts.
func (s *server) stream(w http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	s.open++
	s.quit.Stop()
	s.mu.Unlock()
	defer func() {
		s.mu.Lock()
		if s.open--; s.open == 0 {
			s.quit.Reset(lastVisit)
		}
		s.mu.Unlock()
	}()
	w.Header().Set("Content-Type", "application/x-ndjson")
	c := http.NewResponseController(w)
	enc := json.NewEncoder(w)
	seen := s.first
	for {
		st, now, err := s.look(seen)
		if err != nil { // sparebox was removed from this machine
			return
		}
		seen = now
		if enc.Encode(st) != nil || c.Flush() != nil {
			return
		}
		select {
		case <-r.Context().Done():
			return
		case <-time.After(1500 * time.Millisecond):
		}
	}
}

// Browser shows url in a window of its own when it can, otherwise in the usual browser.
func Browser(url string) error {
	cmd := []string{"xdg-open", url}
	for _, b := range []string{"chromium", "chromium-browser", "google-chrome", "google-chrome-stable", "brave-browser", "microsoft-edge", "vivaldi"} {
		if p, err := exec.LookPath(b); err == nil {
			cmd = []string{p, "--app=" + url, "--window-size=480,900"}
			break
		}
	}
	if _, err := exec.LookPath(cmd[0]); err != nil {
		return fmt.Errorf("no browser found; open this link yourself, it works once: %s", url)
	}
	// Give the browser a life of its own, so that it survives the icon and this command.
	if p, err := exec.LookPath("systemd-run"); err == nil && exec.Command(p, "--user", "--scope", "--quiet", "--collect", "true").Run() == nil {
		cmd = slices.Concat([]string{p, "--user", "--scope", "--quiet", "--collect", "--description=sparebox window", "--"}, cmd)
	}
	c := exec.Command(cmd[0], cmd[1:]...)
	if err := c.Start(); err != nil {
		return err
	}
	go c.Wait()
	return nil
}
