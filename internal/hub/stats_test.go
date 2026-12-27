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

// offer puts a job on a machine as serve does, and returns its reference.
func offer(t *testing.T, s *Store, id, m string) string {
	t.Helper()
	j, err := s.Get(id)
	if err != nil {
		t.Fatal(err)
	}
	j.Status, j.RunsOn, j.Attempt, j.Offered, j.Started = proto.Offered, m, j.Attempt+1, time.Now(), time.Now()
	s.Save(j)
	time.Sleep(3 * time.Millisecond)
	return fmt.Sprintf("%s.%d", id, j.Attempt)
}

func gate(t *testing.T, s *Store, m, request, in string) {
	t.Helper()
	if err := s.Gate(m, request, strings.NewReader(in), new(bytes.Buffer)); err != nil {
		t.Fatalf("%s: %v", request, err)
	}
}

func stats(t *testing.T, s *Store, days int, only string) *Stats {
	t.Helper()
	st, err := s.Stats(days, only)
	if err != nil {
		t.Fatal(err)
	}
	return st
}

func TestStats(t *testing.T) {
	s := setup(t)
	machine(t, s, "pc", proto.Beat{CPUs: 9, MemoryMB: 9000})
	machine(t, s, "vm", proto.Beat{CPUs: 9, MemoryMB: 9000})
	if st := stats(t, s, 0, ""); st.Total.Runs != 0 || st.Total.CPU != nil || len(st.Machines) != 2 || st.String() != "No run yet.\n" {
		t.Errorf("%+v", st)
	}
	id := job(t, s, func(j *proto.Job) {
		j.Command, j.Dir, j.Outputs, j.Item, j.GPU = "secret-command", "/secret-dir", []string{"secret-result"}, "secret-item", true
	})
	os.WriteFile(s.Path(id, "input.tar"), []byte("12345"), 0o600)
	ref := offer(t, s, id, "pc")
	gate(t, s, "pc", "job "+ref, "")
	gate(t, s, "pc", "input "+ref, "")
	gate(t, s, "pc", "output "+ref, "123")
	gate(t, s, "pc", "done "+ref+" 0", "")

	// Lost, then done by the other machine: one run for each.
	again := job(t, s, func(j *proto.Job) { j.Retry = true })
	gate(t, s, "pc", "job "+offer(t, s, again, "pc"), "")
	old := time.Now().Add(-2 * time.Minute)
	os.Chtimes(s.mpath("pc", "beat.json"), old, old)
	s.Sweep()
	if j, _ := s.Get(again); j.Status != proto.Queued || j.Code != 0 || j.Reason != "" || !j.Ended.IsZero() {
		t.Errorf("not as new in the queue: %+v", j)
	}
	ref = offer(t, s, again, "vm")
	gate(t, s, "vm", "job "+ref, "")
	gate(t, s, "vm", "done "+ref+" 130", "cancelled")

	// These never ran.
	j, _ := s.Get(job(t, s, nil))
	offer(t, s, j.ID, "vm")
	j, _ = s.Get(j.ID)
	j.Cancel = true
	s.Save(j)
	s.Sweep()

	st := stats(t, s, 0, "")
	pc, vm := st.Machines[0], st.Machines[1]
	if pc.Runs != 2 || pc.Succeeded != 1 || pc.Failed != 1 || pc.GPURuns != 1 || *pc.Sent != 5 || *pc.Received != 3 || pc.Measured.Data != 2 {
		t.Errorf("pc: %+v", pc)
	}
	if vm.Runs != 1 || vm.Cancelled != 1 || *vm.Sent != 0 || *vm.Wakes != 0 || *vm.Wait > 5 || st.Total.Runs != 3 {
		t.Errorf("vm: %+v", vm)
	}
	if pc.CPU != nil || pc.PeakMB != nil || pc.Measured.CPU != 0 || !strings.Contains(st.String(), "processor  not measured") {
		t.Error("a measure that nobody took:", st)
	}
	b, _ := os.ReadFile(s.ledger())
	if strings.Contains(string(b), "secret") || bytes.Count(b, []byte("\n")) != 3 {
		t.Errorf("%s", b)
	}
	if i, _ := os.Stat(s.ledger()); i.Mode().Perm() != 0o600 {
		t.Error(i.Mode())
	}
	if only := stats(t, s, 0, "vm"); len(only.Machines) != 1 || only.Total.Runs != 1 {
		t.Error(only)
	}
	if _, err := s.Stats(0, "zz"); err == nil {
		t.Error("unknown machine accepted")
	}
	// What a machine did outlives the machine and the history.
	s.RemoveMachine("pc")
	os.RemoveAll(filepath.Join(s.Dir, "history"))
	os.RemoveAll(filepath.Join(s.Dir, "jobs"))
	if stats(t, s, 0, "pc").Total.Runs != 2 || stats(t, s, 7, "").Total.Runs != 3 {
		t.Error("forgotten")
	}
}

func TestStatsFromHistory(t *testing.T) {
	s := setup(t)
	machine(t, s, "pc", proto.Beat{})
	at := time.Now().Add(-73 * time.Hour)
	past := func(f func(*proto.Job)) *proto.Job {
		at = at.Add(24 * time.Hour)
		j := &proto.Job{ID: NewID(), Command: "secret", CPUs: 2, Status: proto.Finished, RunsOn: "pc", Attempt: 1,
			Created: at, Offered: at.Add(9 * time.Second), Started: at.Add(10 * time.Second), Ended: at.Add(110 * time.Second)}
		if f != nil {
			f(j)
		}
		os.Mkdir(s.Path(j.ID), 0o700)
		s.Save(j)
		return j
	}
	s.Archive(past(nil))
	s.Archive(past(func(j *proto.Job) { j.Attempt, j.Retry, j.Code = 2, true, 75 })) // nobody knows when it was queued again
	s.Archive(past(func(j *proto.Job) { j.RunsOn = "" }))
	s.Archive(past(func(j *proto.Job) { j.Started = j.Offered.Add(time.Microsecond) })) // cancelled before it started
	for range 3 {
		st := stats(t, s, 0, "")
		u := st.Total
		if u.Runs != 2 || u.Seconds != 200 || *u.Wait != 10 || u.Measured.Wait != 1 || u.Sent != nil || u.Wakes != nil || u.Longest.Seconds != 100 {
			t.Fatalf("%+v", u)
		}
	}
	// The first run that ends after an update brings the history in before it is cleaned.
	os.Remove(s.ledger())
	fresh := past(func(j *proto.Job) {
		cpu, mb := 100.0, int64(300)
		j.Started, j.Ended, j.CPUSeconds, j.PeakMB = time.Now().Add(-time.Minute), time.Now(), &cpu, &mb
	})
	s.record(fresh)
	os.RemoveAll(filepath.Join(s.Dir, "history"))
	os.RemoveAll(filepath.Join(s.Dir, "jobs"))
	// A line cut by a crash spoils neither the ones before nor the next one, and doubles count once.
	f, _ := os.OpenFile(s.ledger(), os.O_APPEND|os.O_WRONLY, 0o600)
	f.WriteString(`{"job":"2026`)
	f.Close()
	s.record(fresh)
	s.record(past(nil))
	st := stats(t, s, 0, "")
	if u := st.Total; u.Runs != 4 || *u.CPU != 83.3 || u.Measured.CPU != 1 || *u.PeakMB != 300 {
		t.Errorf("%+v", u)
	}
	if !strings.Contains(st.String(), "83% of the cores given to the runs, on average (measured on 1 of 4 runs)") {
		t.Error(st)
	}
	if n := stats(t, s, 1, "").Total.Runs; n != 2 {
		t.Error("last day:", n)
	}
}

// Programs read this: a field may be added, never removed or renamed.
func TestStatsJSON(t *testing.T) {
	s := setup(t)
	machine(t, s, "pc", proto.Beat{})
	b, _ := json.Marshal(stats(t, s, 0, ""))
	usage := `"runs":0,"succeeded":0,"failed":0,"cancelled":0,"gpu_runs":0,"seconds":0,"wait_seconds_average":null,"cpu_seconds":null,"cpu_percent":null,` +
		`"memory_peak_mb":null,"sent_bytes":null,"received_bytes":null,"wakes":null,"longest":null,"measured":{"wait":0,"cpu":0,"memory":0,"data":0,"wakes":0}`
	want := `"machines":[{"name":"pc",` + usage + `}],"total":{` + usage + `}}`
	if !strings.HasPrefix(string(b), `{"version":1,"days":null,"from":null,"to":"`) || !strings.HasSuffix(string(b), want) {
		t.Errorf("%s", b)
	}
}

func TestWokenOnce(t *testing.T) {
	s := setup(t)
	machine(t, s, "vm", proto.Beat{CPUs: 9, MemoryMB: 9000})
	run := func() bool {
		id := job(t, s, nil)
		gate(t, s, "vm", "job "+offer(t, s, id, "vm"), "")
		j, _ := s.Get(id)
		return *j.Woken
	}
	if s.arrives("vm"); run() {
		t.Error("nobody woke it up")
	}
	s.saveWaking("vm", waking{Until: time.Now().Add(time.Minute)})
	s.arrives("vm")
	os.Remove(s.mpath("vm", "waking.json")) // the waker is quick
	if !run() || run() {
		t.Error("one wake-up, for the first job only")
	}
}

func TestMeasures(t *testing.T) {
	s := setup(t)
	machine(t, s, "pc", proto.Beat{CPUs: 9, MemoryMB: 9000})
	for in, want := range map[string]string{
		"":                       "- -", // a machine that was not updated
		" cpu=1.500 mem=700":     "1.5 700",
		" mem=700 new=1 x":       "- 700",
		" cpu=0.000":             "0 -",
		" cpu=1e9 mem=99999":     "- -", // more than it was given
		" cpu=-1 mem=-1":         "- -",
		" cpu=NaN mem=0":         "- -",
		" cpu=Inf mem=1.5":       "- -",
		" cpu= mem":              "- -",
		" cpu=1 mem=5 cpu=99999": "1 5",
	} {
		id := job(t, s, nil)
		ref := offer(t, s, id, "pc")
		gate(t, s, "pc", "job "+ref, "")
		gate(t, s, "pc", "done "+ref+" 0"+in, "")
		j, _ := s.Get(id)
		cpu, mem := "-", "-"
		if j.CPUSeconds != nil {
			cpu = fmt.Sprint(*j.CPUSeconds)
		}
		if j.PeakMB != nil {
			mem = fmt.Sprint(*j.PeakMB)
		}
		if got := cpu + " " + mem; got != want || j.Status != proto.Finished {
			t.Errorf("%q: got %s, want %s (%s)", in, got, want, j.Status)
		}
	}
}
