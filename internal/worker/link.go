package worker

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/PierreEbele/sparebox/internal/proto"
)

// ssh prepares one outgoing request. Nothing from the user's own SSH setup is used.
func (c *Config) ssh(ctx context.Context, request string) *exec.Cmd {
	a := []string{"-F", "none", "-T", "-i", file("key"), "-p", strconv.Itoa(c.Port)}
	for _, o := range []string{"IdentitiesOnly=yes", "IdentityAgent=none", "BatchMode=yes", "StrictHostKeyChecking=yes",
		"UserKnownHostsFile=" + file("known_hosts"), "GlobalKnownHostsFile=/dev/null", "UpdateHostKeys=no", "ConnectTimeout=15",
		"ServerAliveInterval=15", "ServerAliveCountMax=3", "ClearAllForwardings=yes", "ForwardAgent=no", "ControlMaster=no",
		"ControlPath=none", "LogLevel=ERROR"} {
		a = append(a, "-o", o)
	}
	x := exec.CommandContext(ctx, "ssh", append(a, "--", c.Hub, request)...)
	x.WaitDelay = 5 * time.Second
	return x
}

var errRefused = errors.New("the hub refused")

// ask sends one request. Codes other than 255 mean that the hub answered no: trying again is useless.
func (c *Config) ask(ctx context.Context, request string, in io.Reader, out io.Writer) error {
	x := c.ssh(ctx, request)
	var se bytes.Buffer
	x.Stdin, x.Stdout, x.Stderr = in, out, &se
	err := x.Run()
	if err == nil {
		return nil
	}
	m := proto.Clean(strings.TrimSpace(se.String()), 200)
	var e *exec.ExitError
	if errors.As(err, &e) && e.ExitCode() > 0 && e.ExitCode() != 255 {
		return fmt.Errorf("%w: %s", errRefused, m)
	}
	return fmt.Errorf("connection to the hub: %w: %s", err, m)
}

// insist repeats a request until it goes through, the hub refuses, or time is up.
func (c *Config) insist(ctx context.Context, f func() error) error {
	for wait := 2 * time.Second; ; wait = min(wait*2, 30*time.Second) {
		err := f()
		if err == nil || errors.Is(err, errRefused) {
			return err
		}
		select {
		case <-ctx.Done():
			return err
		case <-time.After(wait):
		}
	}
}

// spool keeps the log of a job on disk, so a network cut loses nothing.
type spool struct {
	mu   sync.Mutex
	f    *os.File
	size int64
	full bool
	done bool
	more chan struct{}
}

func newSpool(p string) (*spool, error) {
	f, err := os.OpenFile(p, os.O_CREATE|os.O_TRUNC|os.O_RDWR, 0o600)
	return &spool{f: f, more: make(chan struct{}, 1)}, err
}

func (s *spool) wake() {
	select {
	case s.more <- struct{}{}:
	default:
	}
}

func (s *spool) Write(b []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	n := len(b)
	const note = "\n[sparebox] log cut here: too long\n"
	if s.full {
		return n, nil
	}
	if room := proto.MaxLog - int64(len(note)) - s.size; int64(n) > room {
		b, s.full = append(append([]byte{}, b[:room]...), note...), true
	}
	w, err := s.f.WriteAt(b, s.size)
	s.size += int64(w)
	s.wake()
	return n, err
}

func (s *spool) say(format string, a ...any) { fmt.Fprintf(s, "[sparebox] "+format+"\n", a...) }

func (s *spool) close() { s.mu.Lock(); s.done = true; s.mu.Unlock(); s.wake() }

// send follows the log to the hub, starting again from what the hub already has.
func (s *spool) send(ctx context.Context, c *Config, ref string) error {
	return c.insist(ctx, func() error {
		ctx, stop := context.WithCancel(ctx)
		defer stop()
		x := c.ssh(ctx, "log "+ref)
		in, err := x.StdinPipe()
		if err != nil {
			return err
		}
		out, err := x.StdoutPipe()
		if err != nil {
			return err
		}
		if err := x.Start(); err != nil {
			return err
		}
		fail := func(err error) error { stop(); x.Wait(); return err }
		var pos int64
		if _, err := fmt.Fscanln(out, &pos); err != nil {
			if x.Wait(); x.ProcessState.ExitCode() == 1 && ctx.Err() == nil {
				time.Sleep(time.Second) // busy with the previous connection, or refused: the end of the job settles it
			}
			return errors.New("no answer")
		}
		gone := make(chan struct{})
		go func() { io.Copy(io.Discard, out); close(gone) }()
		buf := make([]byte, 64<<10)
		for {
			s.mu.Lock()
			size, done := s.size, s.done
			s.mu.Unlock()
			for pos < size {
				n, err := s.f.ReadAt(buf[:min(int64(len(buf)), size-pos)], pos)
				if n == 0 {
					return fail(err)
				}
				if _, err := in.Write(buf[:n]); err != nil {
					return fail(err)
				}
				pos += int64(n)
			}
			if done {
				in.Close()
				<-gone
				return x.Wait()
			}
			select {
			case <-s.more:
			case <-gone:
				return fail(errors.New("connection lost"))
			case <-ctx.Done():
				return fail(ctx.Err())
			}
		}
	})
}
