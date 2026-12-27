package tray

import (
	"bytes"
	"context"
	"sync/atomic"
	"testing"
	"time"
)

func TestToggle(t *testing.T) {
	var open, most, opened atomic.Int32
	closeIt := make(chan struct{})
	g := &toggle{run: func(ctx context.Context) {
		n := open.Add(1)
		opened.Add(1)
		most.Store(max(most.Load(), n))
		select {
		case <-ctx.Done():
			time.Sleep(20 * time.Millisecond) // closing takes a little time
		case <-closeIt:
		}
		open.Add(-1)
	}}
	see := func(what string, want int32) {
		t.Helper()
		time.Sleep(50 * time.Millisecond)
		if n := open.Load(); n != want {
			t.Errorf("%s: %d open, want %d", what, n, want)
		}
	}
	click := g.click
	click()
	see("first click", 1)
	click()
	see("second click", 0)
	click()
	see("third click", 1)
	closeIt <- struct{}{}
	see("closed by its own button", 0)
	click()
	see("click after that", 1)
	g.show()
	see("asked by the command", 1)
	click()
	see("closed", 0)
	g.wait = 200 * time.Millisecond
	time.Sleep(g.wait)
	click()
	click()
	see("double click", 1)
	g.wait = 0
	click()
	opened.Store(0)
	for range 40 {
		go click()
	}
	time.Sleep(time.Second)
	if most.Load() != 1 || opened.Load() != 20 || open.Load() != 0 {
		t.Errorf("many clicks: %d at once, opened %d times, %d left", most.Load(), opened.Load(), open.Load())
	}
}

func TestIcon(t *testing.T) {
	seen := [][]byte{}
	for _, k := range []string{"ready", "off", "paused", "busy"} {
		seen = append(seen, icon(k, 0))
	}
	seen = append(seen, icon("busy", levels))
	for i := range seen {
		for j := range i {
			if bytes.Equal(seen[i], seen[j]) {
				t.Errorf("icons %d and %d look the same", i, j)
			}
		}
	}
}
