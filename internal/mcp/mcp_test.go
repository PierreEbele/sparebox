package mcp

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/PierreEbele/sparebox/internal/hub"
)

func TestDefaultsAreTold(t *testing.T) {
	d := t.TempDir()
	t.Setenv("SPAREBOX_HOME", d)
	os.MkdirAll(filepath.Join(d, "hub"), 0o700)
	text := func(v any) string { b, _ := json.Marshal(v); return string(b) }
	plain := text(tools)
	if text(offered()) != plain {
		t.Error("changed without any setting")
	}
	x := hub.Defaults{Image: "kit", CPUs: 6, MemoryMB: 7168, ThirdParty: true, Retry: true}
	if err := x.Save(); err != nil {
		t.Fatal(err)
	}
	got := text(offered())
	for _, w := range []string{"image=kit", "Cores, 6 by default", "7168 by default", "third-party=on", "sparebox.private"} {
		if !strings.Contains(got, w) {
			t.Error("missing:", w)
		}
	}
	if strings.Contains(got, "Only if the user agreed") {
		t.Error("says the opposite of the settings")
	}
	if text(tools) != plain {
		t.Error("the plain list was changed")
	}
}

func TestSilenceIsNotAnAnswer(t *testing.T) {
	var a arguments
	json.Unmarshal([]byte(`{"dir":"/x","command":"true","retry":false}`), &a)
	if a.ThirdParty != nil || a.Retry == nil || *a.Retry {
		t.Error(a.ThirdParty, a.Retry)
	}
}

// Clients give up after a minute or so: run must hand over an id before that, even with a huge folder.
func TestRunAnswersInTime(t *testing.T) {
	t.Setenv("SPAREBOX_HOME", t.TempDir())
	t.Setenv("SPAREBOX_AUTHORIZED_KEYS", t.TempDir()+"/keys")
	s, err := hub.Open()
	if err != nil {
		t.Fatal(err)
	}
	if err := s.AddMachine("pc", "ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAA"+strings.Repeat("p", 44)); err != nil {
		t.Fatal(err)
	}
	os.WriteFile(filepath.Join(s.Dir, "machines", "pc", "beat.json"), []byte(`{"cpus":8,"memory_mb":9000,"free_mb":9000,"max_minutes":720}`), 0o600)
	if longestWait > 50*time.Second || defaultWait > longestWait {
		t.Error("too long for the usual clients")
	}
	longestWait = 300 * time.Millisecond
	defer func() { longestWait = 50 * time.Second }()

	free, held := make(chan bool), make(chan bool)
	go s.Lock(func() error { close(held); <-free; return nil }) // as slow to send as a huge folder
	<-held
	a := arguments{Dir: t.TempDir(), Command: "true", WaitSeconds: 600}
	t0 := time.Now()
	out, err := call(context.Background(), s, "run", a)
	if err != nil || !strings.Contains(out, "still being sent") || time.Since(t0) > 5*time.Second {
		t.Fatal(time.Since(t0), out, err)
	}
	_, id, _ := strings.Cut(out, "with id ")
	id = strings.TrimSuffix(strings.TrimSpace(id), ".")
	close(free)
	if out, err = call(context.Background(), s, "wait", arguments{ID: id, WaitSeconds: 600}); err != nil || !strings.Contains(out, "Call wait with id "+id) || !strings.Contains(out, "In the queue") {
		t.Error(out, err)
	}
	if _, err = call(context.Background(), s, "cancel", arguments{ID: id}); err != nil {
		t.Error(err)
	}
	// An error that comes at once is told at once.
	if _, err = call(context.Background(), s, "run", arguments{Dir: "/", Command: "true"}); err == nil || !strings.Contains(err.Error(), "one project") {
		t.Error(err)
	}
}

// A client may close its side as soon as it has asked.
func TestAskedThenLeft(t *testing.T) {
	t.Setenv("SPAREBOX_HOME", t.TempDir())
	t.Setenv("SPAREBOX_AUTHORIZED_KEYS", t.TempDir()+"/keys")
	s, err := hub.Open()
	if err != nil {
		t.Fatal(err)
	}
	s.AddMachine("pc", "ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAA"+strings.Repeat("p", 44))
	os.WriteFile(filepath.Join(s.Dir, "machines", "pc", "beat.json"), []byte(`{"cpus":8,"memory_mb":9000,"free_mb":9000,"max_minutes":720}`), 0o600)
	held := make(chan bool)
	go s.Lock(func() error { close(held); time.Sleep(500 * time.Millisecond); return nil })
	<-held
	dir, _ := json.Marshal(t.TempDir())
	ask := `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"run","arguments":{"command":"true","dir":` + string(dir) + `}}}` + "\n"
	var out strings.Builder
	if err := Serve(s, "test", strings.NewReader(ask), &out); err != nil {
		t.Fatal(err)
	}
	if len(s.Jobs()) != 1 || !strings.Contains(out.String(), "In the queue") {
		t.Error("the job was lost:", out.String())
	}
}

func TestStatsTool(t *testing.T) {
	t.Setenv("SPAREBOX_HOME", t.TempDir())
	s, err := hub.Open()
	if err != nil {
		t.Fatal(err)
	}
	if out, err := call(context.Background(), s, "stats", arguments{}); err != nil || out != "No run yet.\n" {
		t.Error(out, err)
	}
	if _, err := call(context.Background(), s, "stats", arguments{Machine: "zz"}); err == nil {
		t.Error("unknown machine accepted")
	}
}

func TestLabelTool(t *testing.T) {
	t.Setenv("SPAREBOX_HOME", t.TempDir())
	t.Setenv("SPAREBOX_AUTHORIZED_KEYS", t.TempDir()+"/keys")
	s, err := hub.Open()
	if err != nil {
		t.Fatal(err)
	}
	s.AddMachine("pc", "ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAA"+strings.Repeat("p", 44))
	os.WriteFile(filepath.Join(s.Dir, "machines", "pc", "beat.json"), []byte(`{"cpus":8,"memory_mb":9000,"free_mb":9000,"max_minutes":720}`), 0o600)
	ask := func(dir, more string) (string, error) {
		var a arguments
		if err := json.Unmarshal([]byte(`{"command":"true","wait_seconds":1`+more+`}`), &a); err != nil {
			t.Fatal(err)
		}
		a.Dir = dir
		return call(context.Background(), s, "run", a)
	}
	if _, err := ask(t.TempDir(), `,"label":"Not One"`); err == nil || len(s.Jobs()) != 0 {
		t.Error("a wrong label was sent:", err)
	}
	if out, err := ask(t.TempDir(), `,"label":"montage"`); err != nil || len(s.Jobs()) != 1 || s.Jobs()[0].Label != "montage" {
		t.Error(out, err)
	}
	d := t.TempDir()
	os.WriteFile(filepath.Join(d, "sparebox.label"), []byte("Not One"), 0o600)
	if out, err := ask(d, ""); err != nil || len(s.Jobs()) != 2 || s.Jobs()[1].Label != "" || !strings.Contains(out, "No label") {
		t.Error(out, err)
	}
}
