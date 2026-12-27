package hub

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/PierreEbele/sparebox/internal/proto"
)

const key = "ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAA"

func fakeKey(c string) string { return key + strings.Repeat(c, 68-len("AAAAC3NzaC1lZDI1NTE5AAAA")) }

func setup(t *testing.T) *Store {
	t.Helper()
	d := t.TempDir()
	t.Setenv("SPAREBOX_HOME", d)
	t.Setenv("SPAREBOX_AUTHORIZED_KEYS", filepath.Join(d, "authorized_keys"))
	s, err := Open()
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func machine(t *testing.T, s *Store, name string, b proto.Beat) {
	t.Helper()
	if _, err := s.Machine(name); err != nil {
		if err := s.AddMachine(name, fakeKey(name[:1])); err != nil {
			t.Fatal(err)
		}
	}
	if b.MaxMinutes == 0 {
		b.MaxMinutes = 720
	}
	if b.FreeMB == 0 {
		b.FreeMB = 1 << 20
	}
	raw, _ := json.Marshal(b)
	os.WriteFile(s.mpath(name, "beat.json"), raw, 0o600)
}

var count int

func job(t *testing.T, s *Store, f func(*proto.Job)) string {
	t.Helper()
	count++
	j := &proto.Job{ID: NewID(), Command: "true", CPUs: 1, MemoryMB: 1000, Minutes: 10, Status: proto.Queued,
		Created: time.Now().Add(time.Duration(count) * time.Millisecond)}
	if f != nil {
		f(j)
	}
	os.Mkdir(s.Path(j.ID), 0o700)
	if err := s.Save(j); err != nil {
		t.Fatal(err)
	}
	return j.ID
}

func next(s *Store, m string) string {
	if j := s.Next(m); j != nil {
		return j.ID
	}
	return ""
}

func start(t *testing.T, s *Store, id, m string) string {
	t.Helper()
	j, _ := s.Get(id)
	j.Status, j.RunsOn, j.Attempt, j.Offered, j.Started = proto.Running, m, j.Attempt+1, time.Now(), time.Now().Add(-time.Minute)
	s.Save(j)
	return fmt.Sprintf("%s.%d", id, j.Attempt)
}

func TestPreferenceAndRoom(t *testing.T) {
	s := setup(t)
	machine(t, s, "big", proto.Beat{CPUs: 2, MemoryMB: 2000})
	machine(t, s, "small", proto.Beat{CPUs: 1, MemoryMB: 1000})
	a, b, c := job(t, s, nil), job(t, s, nil), job(t, s, nil)
	if got := next(s, "small"); got != c {
		t.Errorf("small should get the third job, the first two fit on big; got %q", got)
	}
	if next(s, "big") != a {
		t.Error("big should get the first job")
	}
	start(t, s, a, "big")
	start(t, s, b, "big")
	if next(s, "big") != "" || next(s, "small") != c {
		t.Error("big is full")
	}
	s.Order([]string{"small"})
	if s.Machines()[0].Name != "small" {
		t.Error("order ignored")
	}
}

func TestRules(t *testing.T) {
	s := setup(t)
	machine(t, s, "big", proto.Beat{CPUs: 4, MemoryMB: 4000, GPU: true, Images: []string{"video"}})
	slow := job(t, s, nil)
	fast := job(t, s, func(j *proto.Job) { j.Urgent = true })
	if next(s, "big") != fast {
		t.Error("urgent goes first")
	}
	os.RemoveAll(s.Path(fast))
	machine(t, s, "big", proto.Beat{CPUs: 4, MemoryMB: 4000, Paused: "x"})
	if next(s, "big") != "" {
		t.Error("a paused machine takes nothing")
	}
	machine(t, s, "big", proto.Beat{CPUs: 4, MemoryMB: 4000, FreeMB: 500})
	if next(s, "big") != "" {
		t.Error("its memory is really in use")
	}
	machine(t, s, "big", proto.Beat{CPUs: 4, MemoryMB: 4000, GPU: true, Images: []string{"video"}})
	os.RemoveAll(s.Path(slow))
	for _, f := range []func(*proto.Job){
		func(j *proto.Job) { j.CPUs = 5 }, func(j *proto.Job) { j.MemoryMB = 5000 }, func(j *proto.Job) { j.Image = "other" },
		func(j *proto.Job) { j.Machine = "small" }, func(j *proto.Job) { j.Tools = "apt: jq" }, func(j *proto.Job) { j.Cancel = true },
	} {
		if id := job(t, s, f); next(s, "big") == id {
			t.Errorf("should not run: %s", id)
		}
	}
	g := job(t, s, func(j *proto.Job) { j.GPU, j.Image = true, "video" })
	if next(s, "big") != g {
		t.Error("the card and the image are there")
	}
	start(t, s, g, "big")
	if g2 := job(t, s, func(j *proto.Job) { j.GPU = true }); next(s, "big") == g2 {
		t.Error("one job at a time on the card")
	}
}

func TestBigJobIsNotStarved(t *testing.T) {
	s := setup(t)
	machine(t, s, "big", proto.Beat{CPUs: 2, MemoryMB: 4000})
	start(t, s, job(t, s, nil), "big")
	large := job(t, s, func(j *proto.Job) { j.CPUs = 2 })
	little := job(t, s, nil)
	if next(s, "big") != little {
		t.Error("a small job may fill the gap at first")
	}
	j, _ := s.Get(large)
	j.Created = time.Now().Add(-time.Hour)
	s.Save(j)
	if next(s, "big") != "" {
		t.Error("the big job has waited enough: keep the room for it")
	}
}

func TestLostMachine(t *testing.T) {
	s := setup(t)
	machine(t, s, "big", proto.Beat{CPUs: 9, MemoryMB: 9000})
	a := job(t, s, nil)
	b := job(t, s, func(j *proto.Job) { j.Retry = true })
	start(t, s, a, "big")
	start(t, s, b, "big")
	old := time.Now().Add(-2 * time.Minute)
	os.Chtimes(s.mpath("big", "beat.json"), old, old)
	s.Sweep()
	ja, _ := s.Get(a)
	jb, _ := s.Get(b)
	if ja.Status != proto.Finished || ja.Code != proto.CodeUnavailable || jb.Status != proto.Queued {
		t.Errorf("got %s %d and %s", ja.Status, ja.Code, jb.Status)
	}
	start(t, s, b, "big")
	s.Sweep()
	if jb, _ = s.Get(b); jb.Status != proto.Finished {
		t.Error("started again more than once")
	}
}

func TestMachineTurnedOff(t *testing.T) {
	s := setup(t)
	machine(t, s, "big", proto.Beat{CPUs: 9, MemoryMB: 9000})
	patient := job(t, s, nil)
	hurried := job(t, s, func(j *proto.Job) { j.GiveUp = true })
	status := func(id string) string { s.Sweep(); j, _ := s.Get(id); return j.Status }
	time.Sleep(20 * time.Millisecond)
	if err := s.Gate("big", "bye", strings.NewReader(""), new(bytes.Buffer)); err != nil {
		t.Fatal(err)
	}
	if m, _ := s.Machine("big"); m.Alive() || next(s, "big") != "" {
		t.Error("it said goodbye")
	}
	if status(hurried) != proto.Queued {
		t.Error("a restart must not lose jobs")
	}
	old := time.Now().Add(-time.Minute)
	os.Chtimes(s.mpath("big", "beat.json"), old, old)
	if status(patient) != proto.Queued || status(hurried) != proto.Finished {
		t.Error("only the hurried job should give up")
	}
	time.Sleep(20 * time.Millisecond)
	machine(t, s, "big", proto.Beat{CPUs: 9, MemoryMB: 9000})
	if m, _ := s.Machine("big"); !m.Alive() || next(s, "big") != patient {
		t.Error("it is back")
	}
}

func TestGateKeepsMachinesApart(t *testing.T) {
	s := setup(t)
	machine(t, s, "big", proto.Beat{CPUs: 9, MemoryMB: 9000})
	machine(t, s, "small", proto.Beat{CPUs: 9, MemoryMB: 9000})
	id := job(t, s, nil)
	os.WriteFile(s.Path(id, "input.tar"), []byte("private"), 0o600)
	ref := start(t, s, id, "big")
	try := func(m, req, in string) (string, error) {
		var o bytes.Buffer
		err := s.Gate(m, req, strings.NewReader(in), &o)
		return o.String(), err
	}
	for _, r := range []string{"input " + ref, "log " + ref, "output " + ref, "done " + ref + " 0", "job " + ref} {
		if o, err := try("small", r, "x"); err == nil || o != "" {
			t.Errorf("small did %q: %q", r, o)
		}
	}
	for _, r := range []string{"", "bash", "input", "input ../../etc/passwd.1", "input " + id, "input " + id + ".2", "done " + ref, "done " + ref + " 999", "serve x", "input " + ref + ";id"} {
		if o, err := try("big", r, ""); err == nil || o != "" {
			t.Errorf("big did %q: %q", r, o)
		}
	}
	if _, err := try("nobody", "ping", ""); err == nil {
		t.Error("unknown machine accepted")
	}
	if o, err := try("big", "input "+ref, ""); err != nil || o != "private" {
		t.Error(o, err)
	}
	try("big", "log "+ref, "one ")
	if o, _ := try("big", "log "+ref, "two"); o != "4\n" {
		t.Errorf("the log should go on from 4, got %q", o)
	}
	if _, err := try("big", "done "+ref+" 3", "why\x1b[31m"); err != nil {
		t.Error(err)
	}
	j, _ := s.Get(id)
	if b, _ := os.ReadFile(s.Path(id, "log")); string(b) != "one two" || j.Code != 3 || j.Reason != "why[31m" {
		t.Errorf("%q %d %q", b, j.Code, j.Reason)
	}
}

func TestKeys(t *testing.T) {
	s := setup(t)
	p, _ := authorizedKeys()
	mine := "ssh-ed25519 AAAAmine me@laptop\n\n# a comment\nssh-rsa AAAAB other\n"
	os.WriteFile(p, []byte(mine), 0o600)
	for _, k := range []string{"", "ssh-rsa AAAA", "ssh-ed25519 AAAA", key + "\" command=\"sh", fakeKey("x") + "\nssh-ed25519 AAAA"} {
		if err := s.AddMachine("big", k); err == nil && strings.Count(k, "\n") == 0 {
			t.Errorf("%q accepted", k)
		}
		s.RemoveMachine("big")
	}
	if err := s.AddMachine("big", fakeKey("b")); err != nil {
		t.Fatal(err)
	}
	if s.AddMachine("small", fakeKey("b")) == nil {
		t.Error("one key for two machines")
	}
	b, _ := os.ReadFile(p)
	if !strings.HasPrefix(string(b), mine) || !strings.Contains(string(b), `restrict,command="`) || strings.Count(string(b), "\n") != 5 {
		t.Errorf("authorized_keys is now:\n%s", b)
	}
	if err := s.RemoveMachine("big"); err != nil {
		t.Fatal(err)
	}
	if b, _ = os.ReadFile(p); string(b) != mine {
		t.Errorf("other keys changed:\n%q", b)
	}
}

func TestNotes(t *testing.T) {
	s := setup(t)
	if err := s.AddNote("ffmpeg needs the libx264 option", "p", ""); err != nil {
		t.Fatal(err)
	}
	for _, n := range []string{"short", "ffmpeg needs the libx264 option", "the password: hunter2 works", "use ghp_abcdefghijklmnop1234 to clone"} {
		if s.AddNote(n, "p", "") == nil {
			t.Errorf("%q accepted", n)
		}
	}
	if len(s.Notes("LIBX264", "")) != 1 {
		t.Error("not found")
	}
}

func TestNotesAboutAMachine(t *testing.T) {
	s := setup(t)
	machine(t, s, "pc", proto.Beat{})
	machine(t, s, "vm", proto.Beat{})
	// Written by an earlier version, one of them with a misleading text.
	os.WriteFile(filepath.Join(s.Dir, "notes.md"), []byte("- 2026-01-31 [p] use the fast preset\n- 2026-01-31 [@vm] [x] @vm [is not a mark here\n"), 0o600)
	if err := s.AddNote("the disk is small here", "p", "vm"); err != nil {
		t.Fatal(err)
	}
	if err := s.AddNote("the disk is small here", "p", "pc"); err != nil {
		t.Error("true on the other machine as well:", err)
	}
	if s.AddNote("the disk is small here", "p", "vm") == nil || s.AddNote("use the fast preset", "p", "vm") == nil {
		t.Error("already noted")
	}
	if s.AddNote("nobody has this machine", "p", "zz") == nil || s.AddNote("nobody has this machine", "p", "../vm") == nil {
		t.Error("unknown machine")
	}
	if n := s.Notes("", "vm"); len(n) != 3 || !strings.Contains(n[2], " @vm [p] the disk") {
		t.Error(n)
	}
	if n := s.Notes("DISK", "pc"); len(n) != 1 || !strings.Contains(n[0], "@pc") {
		t.Error(n)
	}
	if n := s.Notes("", ""); len(n) != 4 {
		t.Error(n)
	}
}
