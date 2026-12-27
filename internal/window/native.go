package window

import (
	"bufio"
	"context"
	_ "embed"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"sync"
	"time"
)

//go:embed panel.py
var panel string

var errNoNative = errors.New("PySide6 is missing, or no desktop is open")

// native shows a small window of the system, when Python and PySide6 are there. The window only
// draws: it reads the state on its input and writes what was clicked on its output.
func native(ctx context.Context, w *Watcher) error {
	py, err := exec.LookPath("python3")
	if err != nil {
		return errNoNative
	}
	ctx, stop := context.WithCancel(ctx)
	defer stop()
	code, send, err := os.Pipe()
	if err != nil {
		return err
	}
	defer code.Close()
	c := exec.CommandContext(ctx, py, "-I", "/dev/fd/3")
	c.ExtraFiles = []*os.File{code}
	in, err := c.StdinPipe()
	if err != nil {
		return err
	}
	out, err := c.StdoutPipe()
	if err != nil {
		return err
	}
	if err := c.Start(); err != nil {
		send.Close()
		return errNoNative
	}
	go func() { send.WriteString(panel); send.Close() }()

	var mu sync.Mutex
	enc := json.NewEncoder(in)
	tell := func(v any) {
		mu.Lock()
		defer mu.Unlock()
		if enc.Encode(v) != nil {
			stop()
		}
	}
	look := func() {
		st, err := w.Look()
		if err != nil { // sparebox was removed from this machine
			stop()
			return
		}
		tell(st)
	}
	go func() {
		t := time.NewTicker(Every)
		defer t.Stop()
		for {
			look()
			select {
			case <-ctx.Done():
				return
			case <-t.C:
			}
		}
	}()
	shown := false
	for s := bufio.NewScanner(out); s.Scan(); {
		var q order
		if json.Unmarshal(s.Bytes(), &q) != nil {
			continue
		}
		if q.Action == "shown" {
			shown = true
			continue
		}
		go func() {
			if err := q.run(w.card); err != nil {
				tell(map[string]string{"error": err.Error()})
			}
			look()
		}()
	}
	asked := ctx.Err() != nil
	c.Wait()
	if !shown && !asked {
		return errNoNative
	}
	return nil
}
