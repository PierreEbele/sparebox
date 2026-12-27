package hub

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"slices"
	"syscall"
	"time"

	"github.com/PierreEbele/sparebox/internal/proto"
)

// Wake is how the owner of the hub brings a sleeping machine back. The command may hold a key, so it
// is never shown, and neither is what it prints.
type Wake struct {
	Command string `json:"command"`
	Seconds int    `json:"seconds"` // longest wait for the machine
	Path    string `json:"path"`    // PATH of the owner when it was set
}

func (w *Wake) wait() time.Duration { return time.Duration(w.Seconds) * time.Second }

const (
	WakeWait    = 3 * time.Minute
	wakeMax     = 30 * time.Minute
	wakeAfter   = 30 * time.Second // leave this long to machines that are awake but full
	wakeLongest = 3 * time.Hour    // between two tries
)

var wakeAgain = 5 * time.Minute // after a first failure, then twice as long each time

type waking struct {
	Until  time.Time `json:"until,omitzero"`  // a try is going on
	Failed time.Time `json:"failed,omitzero"` // end of the last failed try
	Next   time.Time `json:"next,omitzero"`   // no try before
	Fails  int       `json:"fails"`
	Why    string    `json:"why,omitempty"`
}

// SetWake sets how to wake a machine. An empty command means that it is never woken.
func (s *Store) SetWake(name, command string, wait time.Duration) error {
	if command != "" && (wait < time.Second || wait > wakeMax) {
		return fmt.Errorf("the wait goes from 1s to %s", wakeMax)
	}
	return s.edit(name, func(m *Machine) {
		m.Wake = nil
		if command != "" {
			m.Wake = &Wake{Command: command, Seconds: int(wait.Seconds()), Path: os.Getenv("PATH")}
		}
		os.Remove(s.mpath(name, "waking.json"))
	})
}

// SetThirdParty marks a machine that belongs to someone else, such as a rented one: "on", "off", or
// "ask" when each project has to allow it, whatever the defaults say.
func (s *Store) SetThirdParty(name, how string) error {
	if how != "on" && how != "off" && how != "ask" {
		return errors.New("third-party: write on, off or ask")
	}
	return s.edit(name, func(m *Machine) { m.ThirdParty, m.Ask = how != "off", how == "ask" })
}

func (s *Store) edit(name string, f func(*Machine)) error {
	return s.Lock(func() error {
		m, err := s.Machine(name)
		if err != nil {
			return err
		}
		f(m)
		return s.saveMachine(m)
	})
}

// Asleep tells whether the machine is away and may be woken. One that its owner turned off or put on
// pause is left alone.
func (m *Machine) Asleep() bool {
	return m.Wake != nil && !m.Alive() && !m.Off && !m.Seen.IsZero() && m.Beat.Paused != proto.PausedByOwner
}

func (m *Machine) resting() bool { return time.Now().Before(m.waking.Next) }

// Wakeable tells whether it is worth waiting for a sleeping machine now.
func (m *Machine) Wakeable() bool { return m.Asleep() && !m.resting() }

// Status describes a machine in a few words.
func (m *Machine) Status() string {
	switch {
	case m.Alive() && m.Beat.Paused != "":
		return m.Beat.Paused
	case m.Alive():
		return "ready"
	case !m.Asleep():
		return "off"
	case m.resting():
		return fmt.Sprintf("asleep, did not wake up (%s), next try in %d min", m.waking.Why, int(time.Until(m.waking.Next).Minutes())+1)
	case time.Now().Before(m.waking.Until):
		return "waking up"
	}
	return "asleep, can be woken"
}

// toWake lists the sleeping machines that the queue needs: at most one for each job that no machine
// already awake can take soon.
func (s *Store) toWake() []string {
	machines := s.Machines()
	if !slices.ContainsFunc(machines, (*Machine).Asleep) {
		return nil
	}
	now := time.Now()
	var out []string
	jobs := s.Jobs()
	for _, j := range jobs {
		if j.Status != proto.Queued || j.Cancel {
			continue
		}
		var pick *Machine
		soon := false
		for _, m := range machines {
			if !m.ready() || now.Before(j.Skip[m.Name]) || m.CanEver(j) != "" {
				continue
			}
			soon = true
			if m.HasRoom(j, jobs) {
				pick = m
				break
			}
		}
		if pick == nil && soon && now.Sub(j.Created) < wakeAfter {
			continue
		}
		if pick == nil {
			for _, m := range machines { // best machine first, unless it just failed to wake up
				if !m.Asleep() || m.CanEver(j) != "" || !m.HasRoom(j, jobs) {
					continue
				}
				if pick == nil || pick.resting() && m.waking.Next.Before(pick.waking.Next) {
					pick = m
				}
			}
			if pick == nil {
				continue
			}
			if !slices.Contains(out, pick.Name) {
				out = append(out, pick.Name)
			}
		}
		j.Status, j.RunsOn, j.Started = proto.Offered, pick.Name, now // counts as its own for the next jobs
	}
	return out
}

// WakeUp makes sure that someone wakes the machines the queue needs, and names those worth waiting for.
func (s *Store) WakeUp() (names []string) {
	for _, n := range s.toWake() {
		m, err := s.Machine(n)
		if err != nil {
			continue
		}
		if !m.resting() {
			names = append(names, n)
		}
		if l := s.wakeLock(n); l != nil { // nobody is on it
			l.Close()
			if s.spawn(n) != nil {
				s.wakeFailed(n, "could not start")
			}
		}
	}
	return names
}

func (s *Store) wakeLock(name string) *os.File {
	f, err := os.OpenFile(s.mpath(name, "wake.lock"), os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return nil
	}
	if syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB) != nil {
		f.Close()
		return nil
	}
	return f
}

// cleanEnv leaves out what the agent had in its environment, which may tell about the job.
func cleanEnv(path string) []string {
	e := []string{"PATH=" + path}
	for _, k := range []string{"HOME", "USER", "LOGNAME", "LANG", "XDG_RUNTIME_DIR", "SPAREBOX_HOME"} {
		if v := os.Getenv(k); v != "" {
			e = append(e, k+"="+v)
		}
	}
	return e
}

// spawnWaker starts a process of its own, which outlives the agent and ends with the need.
func spawnWaker(name string) error {
	exe, err := os.Executable()
	if err != nil {
		return err
	}
	c := exec.Command(exe, "waker", name)
	c.Dir, c.Env = "/", cleanEnv(os.Getenv("PATH"))
	c.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	if err := c.Start(); err != nil {
		return err
	}
	go c.Wait()
	return nil
}

// Waker wakes one machine for as long as a job needs it. There is one at a time for each machine.
func (s *Store) Waker(name string) error {
	if _, err := s.Machine(name); err != nil {
		return err
	}
	l := s.wakeLock(name)
	if l == nil {
		return nil
	}
	defer l.Close()
	for {
		s.Lock(func() error { s.Sweep(); return nil })
		if !slices.Contains(s.toWake(), name) {
			return nil
		}
		m, err := s.Machine(name)
		if err != nil {
			return err
		}
		if m.resting() {
			time.Sleep(min(time.Until(m.waking.Next)+10*time.Millisecond, 3*time.Second))
			continue
		}
		if m.Wake != nil {
			s.try(m)
		}
	}
}

func (s *Store) try(m *Machine) {
	name, until := m.Name, time.Now().Add(m.Wake.wait())
	w := m.waking
	w.Until = until
	s.saveWaking(name, w)
	ctx, stop := context.WithDeadline(context.Background(), until)
	defer stop()
	c := exec.CommandContext(ctx, "/bin/sh", "-c", m.Wake.Command)
	c.Env = cleanEnv(m.Wake.Path)
	if c.Dir = os.Getenv("HOME"); c.Dir == "" {
		c.Dir = "/"
	}
	c.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	c.Cancel = func() error { return syscall.Kill(-c.Process.Pid, syscall.SIGKILL) }
	if c.Start() != nil {
		s.wakeFailed(name, "could not start")
		return
	}
	done := make(chan error, 1)
	go func() { done <- c.Wait() }()
	t := time.NewTicker(500 * time.Millisecond)
	defer t.Stop()
	for {
		select {
		case err := <-done:
			if err != nil && ctx.Err() == nil {
				why := "the command failed"
				var e *exec.ExitError
				if errors.As(err, &e) && e.ExitCode() > 0 {
					why = fmt.Sprintf("the command failed with code %d", e.ExitCode())
				}
				s.wakeFailed(name, why)
				return
			}
			done = nil
		case <-t.C:
		}
		if now, err := s.Machine(name); err != nil || now.Alive() {
			os.Remove(s.mpath(name, "waking.json"))
			return
		}
		if !slices.Contains(s.toWake(), name) { // cancelled, or done elsewhere
			w.Until = time.Time{}
			s.saveWaking(name, w)
			return
		}
		if time.Now().After(until) {
			s.wakeFailed(name, fmt.Sprintf("no sign of it after %s", m.Wake.wait()))
			return
		}
	}
}

func (s *Store) saveWaking(name string, w waking) {
	b, _ := json.Marshal(w)
	proto.WriteFile(s.mpath(name, "waking.json"), b, 0o600)
}

func (s *Store) wakeFailed(name, why string) {
	m, err := s.Machine(name)
	if err != nil {
		return
	}
	w := waking{Failed: time.Now(), Fails: m.waking.Fails + 1, Why: why}
	pause := wakeAgain
	for i := 1; i < w.Fails && pause < wakeLongest; i++ {
		pause *= 2
	}
	w.Next = w.Failed.Add(min(pause, wakeLongest))
	s.saveWaking(name, w)
}

// arrives notes that a machine came back while someone was waking it up. Call it before its first beat
// is written: the waker forgets everything as soon as it sees the machine.
func (s *Store) arrives(name string) {
	if m, err := s.Machine(name); err == nil && time.Now().Before(m.waking.Until) {
		proto.WriteFile(s.mpath(name, "woken"), nil, 0o600)
	}
}

// woken tells whether a machine was just woken up, once: the first job it starts was the reason.
func (s *Store) woken(name string) bool {
	i, err := os.Stat(s.mpath(name, "woken"))
	os.Remove(s.mpath(name, "woken"))
	return err == nil && time.Since(i.ModTime()) < 5*time.Minute
}
