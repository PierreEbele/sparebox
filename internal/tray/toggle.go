package tray

import (
	"context"
	"sync"
	"time"
)

// toggle opens the window on a click and closes it on the next one. There is never more than one.
type toggle struct {
	run  func(context.Context) // shows the window until it is closed
	mu   sync.Mutex
	stop context.CancelFunc
	done chan struct{}
	last time.Time
	wait time.Duration // ignores the second half of a double click
}

func (t *toggle) click() {
	t.mu.Lock()
	defer t.mu.Unlock()
	if time.Since(t.last) < t.wait {
		return
	}
	t.last = time.Now()
	if t.done != nil {
		select {
		case <-t.done: // closed with its own button
		default:
			t.stop()
			<-t.done
			t.done = nil
			return
		}
	}
	t.open()
}

// show opens the window, unless it is there already.
func (t *toggle) show() {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.done != nil {
		select {
		case <-t.done:
		default:
			return
		}
	}
	t.open()
}

func (t *toggle) open() {
	ctx, stop := context.WithCancel(context.Background())
	done := make(chan struct{})
	t.stop, t.done = stop, done
	go func() {
		defer close(done)
		defer stop()
		t.run(ctx)
	}()
}
