package window

import (
	"bufio"
	"context"
	_ "embed"
	"encoding/json"
	"errors"
	"io"
	"os"
	"os/exec"
	"sync"
	"time"

	"github.com/PierreEbele/sparebox/internal/worker"
)

//go:embed panel.py
var panel string

var errNoNative = errors.New("PySide6 is missing, or no desktop is open")

// Panel is the window of the system, when Python and PySide6 are there. Its process can be started
// ahead of time and stays hidden between two uses, so that the window comes at once. It only draws: it
// reads the state on its input and writes what was clicked on its output. Hidden, it is told nothing.
type Panel struct {
	w    *Watcher
	mu   sync.Mutex
	proc *process
}

type process struct {
	mu     sync.Mutex
	in     *json.Encoder
	kill   func()
	ready  bool          // written before gone is closed
	gone   chan struct{} // the process ended
	n      int           // number of times it was shown
	closed chan int      // the one that was closed with its own button
}

func NewPanel(w *Watcher) *Panel { return &Panel{w: w} }

func (p *process) tell(v any) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.in.Encode(v) != nil {
		p.kill()
	}
}

// Warm starts the process if needed, without showing anything.
func (p *Panel) Warm() error {
	_, err := p.warm()
	return err
}

func (p *Panel) warm() (*process, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.proc != nil {
		select {
		case <-p.proc.gone:
		default:
			return p.proc, nil
		}
	}
	py, err := exec.LookPath("python3")
	if err != nil {
		return nil, errNoNative
	}
	code, send, err := os.Pipe()
	if err != nil {
		return nil, err
	}
	defer code.Close()
	c := exec.Command(py, "-I", "/dev/fd/3")
	c.ExtraFiles = []*os.File{code}
	in, err := c.StdinPipe()
	if err != nil {
		send.Close()
		return nil, err
	}
	out, err := c.StdoutPipe()
	if err != nil {
		send.Close()
		return nil, err
	}
	if err := c.Start(); err != nil {
		send.Close()
		return nil, errNoNative
	}
	go func() { send.WriteString(panel); send.Close() }()
	x := &process{in: json.NewEncoder(in), kill: func() { c.Process.Kill() }, gone: make(chan struct{}), closed: make(chan int, 8)}
	go func() {
		defer close(x.gone)
		p.listen(x, out)
		c.Wait()
	}()
	if st, err := p.w.Look(); err == nil {
		x.tell(st) // drawn once while hidden: the first time is the slow one
	}
	p.proc = x
	return x, nil
}

func (p *Panel) listen(x *process, out io.Reader) {
	for s := bufio.NewScanner(out); s.Scan(); {
		var q struct {
			order
			N int `json:"n"`
		}
		if json.Unmarshal(s.Bytes(), &q) != nil {
			continue
		}
		switch q.Action {
		case "ready":
			x.ready = true
		case "closed":
			x.closed <- q.N
		default:
			go func() {
				if err := q.run(p.w.card); err != nil {
					x.tell(map[string]string{"error": err.Error()})
				}
				if st, err := p.w.Look(); err == nil {
					x.tell(st)
				}
			}()
		}
	}
}

// Stop ends the process.
func (p *Panel) Stop() {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.proc != nil {
		p.proc.kill()
		<-p.proc.gone
		p.proc = nil
	}
}

// show brings the window until it is closed, or until ctx ends.
func (p *Panel) show(ctx context.Context) error {
	x, err := p.warm()
	if err != nil {
		return err
	}
	x.n++
	x.tell(map[string]any{"show": x.n, "state": p.w.Last()}) // what is known already: do not wait for a measure
	stop := make(chan struct{})
	defer close(stop)
	go func() {
		t := time.NewTicker(Every)
		defer t.Stop()
		for {
			st, err := p.w.Look()
			if err != nil { // sparebox was removed from this machine
				x.kill()
				return
			}
			select {
			case <-stop:
				return
			default:
				x.tell(st)
			}
			select {
			case <-stop:
				return
			case <-t.C:
			}
		}
	}()
	for {
		select {
		case <-ctx.Done():
			x.tell(map[string]bool{"hide": true})
			return nil
		case n := <-x.closed:
			if n == x.n {
				return nil
			}
		case <-x.gone:
			if !x.ready {
				return errNoNative
			}
			return nil
		}
	}
}

// Show brings the window, or the page where PySide6 is missing, and returns once it is closed.
func (p *Panel) Show(ctx context.Context) error {
	if _, err := worker.Load(); err != nil {
		return err
	}
	if err := p.show(ctx); err != errNoNative {
		return err
	}
	return Page(ctx, p.w, Browser)
}
