package hub

import (
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/PierreEbele/sparebox/internal/proto"
)

var roomy = proto.Beat{CPUs: 4, MemoryMB: 4000}

// sleeper is a machine that stopped answering a while ago. Its wake command leaves a mark, runs extra,
// and the machine comes back when come is true.
func sleeper(t *testing.T, s *Store, name, extra string, come bool) (tries func() int) {
	t.Helper()
	machine(t, s, name, roomy)
	nap(s, name)
	marks := filepath.Join(t.TempDir(), "marks")
	cmd := "echo x >> " + marks + "; " + extra
	if come {
		cmd += "; touch " + s.mpath(name, "beat.json")
	}
	if err := s.SetWake(name, cmd, time.Second); err != nil {
		t.Fatal(err)
	}
	return func() int { b, _ := os.ReadFile(marks); return strings.Count(string(b), "x") }
}

func nap(s *Store, name string) {
	old := time.Now().Add(-10 * time.Minute)
	os.Chtimes(s.mpath(name, "beat.json"), old, old)
}

// wakers run inside the test instead of in processes of their own.
func wakers(t *testing.T, s *Store) *atomic.Int32 {
	var n atomic.Int32
	var wg sync.WaitGroup
	s.spawn = func(name string) error {
		n.Add(1)
		wg.Add(1)
		go func() { defer wg.Done(); s.Waker(name) }()
		return nil
	}
	before := wakeAgain
	t.Cleanup(func() {
		for _, j := range s.Jobs() { // the need ends, so do the wakers
			j.Cancel = true
			s.Save(j)
		}
		wg.Wait()
		wakeAgain = before
	})
	return &n
}

func until(t *testing.T, what string, f func() bool) {
	t.Helper()
	for end := time.Now().Add(8 * time.Second); time.Now().Before(end); time.Sleep(20 * time.Millisecond) {
		if f() {
			return
		}
	}
	t.Fatal("still waiting for: " + what)
}

func see(s *Store, name string) string { m, _ := s.Machine(name); return m.Status() }

func TestWake(t *testing.T) {
	s := setup(t)
	wakers(t, s)
	t.Setenv("AGENT_SECRET", "hunter2")
	tries := sleeper(t, s, "vm", "env > "+s.Dir+"/env; echo hunter3 >&2; sleep 0.3", true)
	if got := see(s, "vm"); got != "asleep, can be woken" {
		t.Error(got)
	}
	if s.WakeUp(); tries() != 0 {
		t.Error("woken for nothing")
	}
	id := job(t, s, func(j *proto.Job) { j.GiveUp, j.Command = true, "private words" })
	s.Sweep()
	if j, _ := s.Get(id); j.Status != proto.Queued {
		t.Fatal("gave up although the machine can be woken")
	}
	if w := s.WakeUp(); len(w) != 1 || w[0] != "vm" {
		t.Error(w)
	}
	until(t, "waking up", func() bool { return see(s, "vm") == "waking up" })
	until(t, "ready", func() bool { return see(s, "vm") == "ready" })
	if next(s, "vm") != id || tries() != 1 {
		t.Error("the job should go to the machine, woken once:", tries())
	}
	env, _ := os.ReadFile(s.Dir + "/env")
	if !strings.Contains(string(env), "PATH=") || strings.Contains(string(env), "hunter2") || strings.Contains(string(env), "private") || strings.Contains(string(env), id) {
		t.Errorf("the command knows too much:\n%s", env)
	}
}

func TestWakeFails(t *testing.T) {
	for what, extra := range map[string]string{"no sign of it after 1s": "sleep 60", "failed with code 7": "echo key-1234; exit 7"} {
		t.Run(what, func(t *testing.T) {
			s := setup(t)
			wakers(t, s)
			wakeAgain = 300 * time.Millisecond
			tries := sleeper(t, s, "vm", extra, false)
			hurried := job(t, s, func(j *proto.Job) { j.GiveUp = true })
			patient := job(t, s, nil)
			t0 := time.Now()
			s.WakeUp()
			until(t, "giving up", func() bool {
				s.Lock(func() error { s.Sweep(); return nil })
				j, _ := s.Get(hurried)
				return j.Status == proto.Finished
			})
			j, _ := s.Get(hurried)
			if j.Code != proto.CodeUnavailable || !strings.Contains(j.Reason, "vm did not wake up") || !strings.Contains(j.Reason, what) || strings.Contains(j.Reason, "key") {
				t.Errorf("code %d: %s", j.Code, j.Reason)
			}
			if d := time.Since(t0); d > 3*time.Second {
				t.Error("too long:", d)
			}
			var waits []time.Duration
			until(t, "three failures", func() bool {
				m, _ := s.Machine("vm")
				if n := m.waking.Fails; n > len(waits) {
					waits = append(waits, m.waking.Next.Sub(m.waking.Failed).Round(10*time.Millisecond))
				}
				return m.waking.Fails >= 3
			})
			if last := waits[len(waits)-1]; last != 4*wakeAgain {
				t.Error("each wait should be twice the one before:", waits)
			}
			if j, _ := s.Get(patient); j.Status != proto.Queued || tries() != 3 {
				t.Error("the patient job should still wait:", j.Status, tries())
			}
			if !strings.Contains(see(s, "vm"), "next try in 1 min") {
				t.Error(see(s, "vm"))
			}
			// It comes back by itself: what happened before no longer counts.
			machine(t, s, "vm", roomy)
			nap := time.Now().Add(time.Second)
			os.Chtimes(s.mpath("vm", "beat.json"), nap, nap)
			if m, _ := s.Machine("vm"); m.waking.Fails != 0 || !m.Alive() {
				t.Error("failures not forgotten")
			}
		})
	}
}

func TestLongestPause(t *testing.T) {
	s := setup(t)
	sleeper(t, s, "vm", "true", false)
	for range 12 {
		s.wakeFailed("vm", "x")
	}
	if m, _ := s.Machine("vm"); m.waking.Next.Sub(m.waking.Failed) != wakeLongest {
		t.Error(m.waking)
	}
}

func TestNeverWakeWhatWasTurnedOff(t *testing.T) {
	for what, f := range map[string]func(s *Store){
		"off":        func(s *Store) { s.Gate("vm", "bye", strings.NewReader(""), new(strings.Builder)) },
		"on pause":   func(s *Store) { b := roomy; b.Paused = proto.PausedByOwner; machine(t, s, "vm", b); nap(s, "vm") },
		"no command": func(s *Store) { s.SetWake("vm", "", 0) },
	} {
		s := setup(t)
		n := wakers(t, s)
		sleeper(t, s, "vm", "true", true)
		f(s)
		id := job(t, s, func(j *proto.Job) { j.GiveUp = true })
		s.WakeUp()
		s.Sweep()
		if j, _ := s.Get(id); n.Load() != 0 || j.Status != proto.Finished || see(s, "vm") != "off" {
			t.Errorf("%s: %d wakers, job %s, machine %s", what, n.Load(), j.Status, see(s, "vm"))
		}
	}
	s := setup(t) // stopping with the computer is not a wish to be left alone
	sleeper(t, s, "vm", "true", true)
	s.Gate("vm", "rest", strings.NewReader(""), new(strings.Builder))
	if see(s, "vm") != "asleep, can be woken" {
		t.Error(see(s, "vm"))
	}
}

func TestOneWakeAtATime(t *testing.T) {
	s := setup(t)
	wakers(t, s)
	tries := sleeper(t, s, "vm", "sleep 0.5", true)
	other := sleeper(t, s, "zz", "true", true)
	job(t, s, nil)
	job(t, s, nil)
	var wg sync.WaitGroup
	for range 10 {
		wg.Add(1)
		go func() { defer wg.Done(); s.WakeUp() }()
	}
	wg.Wait()
	until(t, "ready", func() bool { return see(s, "vm") == "ready" })
	s.WakeUp()
	time.Sleep(100 * time.Millisecond)
	if tries() != 1 || other() != 0 {
		t.Errorf("both jobs fit on the first machine: woken %d times, and the other %d", tries(), other())
	}
	for range 3 { // too many for one
		job(t, s, nil)
	}
	for _, j := range s.Jobs() {
		j.Created = j.Created.Add(-time.Minute)
		s.Save(j)
	}
	if s.WakeUp(); true {
		until(t, "help", func() bool { return other() == 1 })
	}
}

func TestAwakeMachinesFirst(t *testing.T) {
	s := setup(t)
	n := wakers(t, s)
	machine(t, s, "pc", proto.Beat{CPUs: 1, MemoryMB: 1000})
	sleeper(t, s, "vm", "true", true)
	a := job(t, s, nil)
	if s.WakeUp(); n.Load() != 0 {
		t.Error("the machine already awake has room")
	}
	start(t, s, a, "pc")
	b := job(t, s, nil)
	if s.WakeUp(); n.Load() != 0 {
		t.Error("too early: it may soon have room")
	}
	j, _ := s.Get(b)
	j.Created = time.Now().Add(-wakeAfter)
	s.Save(j)
	if s.WakeUp(); n.Load() != 1 {
		t.Error("it stays full: wake the other one")
	}
}

func TestThirdParty(t *testing.T) {
	s := setup(t)
	n := wakers(t, s)
	sleeper(t, s, "vm", "true", true)
	if err := s.SetThirdParty("vm", true); err != nil {
		t.Fatal(err)
	}
	no := job(t, s, func(j *proto.Job) { j.GiveUp = true })
	s.WakeUp()
	s.Sweep()
	if j, _ := s.Get(no); n.Load() != 0 || j.Status != proto.Finished {
		t.Error("woken for a job that may not go there")
	}
	named := job(t, s, func(j *proto.Job) { j.Machine = "vm" })
	machine(t, s, "vm", roomy)
	if next(s, "vm") != "" {
		t.Error("naming the machine is not an agreement")
	}
	yes := job(t, s, func(j *proto.Job) { j.ThirdParty = true })
	if next(s, "vm") != yes {
		t.Error("this one is allowed")
	}
	if m, _ := s.Machine("vm"); m.Wake == nil {
		t.Error("the wake command was lost")
	}
	_ = named
}

// The way the documentation tells to use a key: a script reads it from a private file.
func TestKeyStaysInItsFile(t *testing.T) {
	const key = "key-5f1e77"
	s := setup(t)
	wakers(t, s)
	d := t.TempDir()
	os.WriteFile(d+"/key", []byte(key), 0o600)
	os.WriteFile(d+"/wake.sh", []byte("#!/bin/sh\nWAKE_KEY=$(cat "+d+"/key) || exit 1\nexport WAKE_KEY\n"+
		"[ \"$WAKE_KEY\" = "+key+" ] && cat /proc/[0-9]*/cmdline > "+d+"/args 2>/dev/null\necho $WAKE_KEY; echo $WAKE_KEY >&2; exit 4\n"), 0o700)
	machine(t, s, "vm", roomy)
	nap(s, "vm")
	if err := s.SetWake("vm", d+"/wake.sh", time.Second); err != nil {
		t.Fatal(err)
	}
	id := job(t, s, func(j *proto.Job) { j.GiveUp = true })
	s.WakeUp()
	until(t, "failure", func() bool { return strings.Contains(see(s, "vm"), "code 4") })
	s.Sweep()
	if j, _ := s.Get(id); j.Status != proto.Finished || strings.Contains(j.Reason, key) || strings.Contains(see(s, "vm"), key) {
		t.Error("shown, or still waiting:", j.Status, j.Reason)
	}
	args, _ := os.ReadFile(d + "/args")
	if len(args) == 0 || strings.Contains(string(args), key) {
		t.Error("the key is in the arguments of a process")
	}
	filepath.WalkDir(s.Dir, func(p string, e os.DirEntry, err error) error {
		if b, _ := os.ReadFile(p); strings.Contains(string(b), key) {
			t.Error("the key was written in", p)
		}
		return nil
	})
}
