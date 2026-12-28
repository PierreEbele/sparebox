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

func TestLabelStaysOnTheHub(t *testing.T) {
	s := setup(t)
	machine(t, s, "pc", proto.Beat{CPUs: 9, MemoryMB: 9000})
	machine(t, s, "vm", proto.Beat{CPUs: 9, MemoryMB: 9000})
	id := job(t, s, func(j *proto.Job) { j.Label, j.Retry = "montage", true })
	j, _ := s.Get(id)
	if m := j.ForMachine(); m.Label != "" || j.Label != "montage" {
		t.Error(m.Label, j.Label)
	}
	var out bytes.Buffer
	if err := s.Gate("pc", "job "+offer(t, s, id, "pc"), strings.NewReader(""), &out); err != nil || out.Len() == 0 || strings.Contains(out.String(), "montage") {
		t.Errorf("%v %s", err, &out)
	}

	// Lost, then done elsewhere: the label follows, in the ledger and in the history.
	old := time.Now().Add(-2 * time.Minute)
	os.Chtimes(s.mpath("pc", "beat.json"), old, old)
	s.Sweep()
	ref := offer(t, s, id, "vm")
	gate(t, s, "vm", "job "+ref, "")
	gate(t, s, "vm", "done "+ref+" 0", "")
	j, _ = s.Get(id)
	s.Archive(j)
	if j, _ = s.Get(id); j.Label != "montage" {
		t.Errorf("history: %+v", j)
	}
	b, _ := os.ReadFile(s.ledger())
	if bytes.Count(b, []byte("\n")) != 2 || bytes.Count(b, []byte(`"label":"montage"`)) != 2 {
		t.Errorf("%s", b)
	}
	// Built again from the history, which only knows the last run.
	os.Remove(s.ledger())
	stats(t, s, 0, "")
	if b, _ = os.ReadFile(s.ledger()); bytes.Count(b, []byte(`"label":"montage"`)) != 1 {
		t.Errorf("%s", b)
	}
}

func TestStatsByLabel(t *testing.T) {
	s := setup(t)
	machine(t, s, "pc", proto.Beat{})
	machine(t, s, "vm", proto.Beat{})
	if st := stats(t, s, 0, ""); st.Labels == nil || len(st.Labels) != 0 {
		t.Errorf("%+v", st.Labels)
	}
	cpu := 50.0
	line := func(label, m string, ago time.Duration, seconds float64, code int, c *float64) run {
		return run{Job: NewID(), Attempt: 1, Machine: m, Label: label, Started: time.Now().Add(-ago).UTC(), Seconds: seconds, Code: code, CPUs: 1, CPUSecond: c}
	}
	const day = 24 * time.Hour
	s.write([]run{
		line("b", "vm", time.Hour, 100, 0, &cpu),
		line("a", "pc", time.Hour, 100, 1, nil),
		line("montage", "vm", 3*day, 200, 0, nil),
		line("montage", "pc", time.Hour, 300, 0, &cpu),
		line("montage", "pc", time.Hour, 10, proto.CodeCancelled, nil),
	})
	// A line from before the labels, with the most work of all.
	f, _ := os.OpenFile(s.ledger(), os.O_APPEND|os.O_WRONLY, 0o600)
	fmt.Fprintf(f, `{"job":"%s","attempt":1,"machine":"vm","started":"%s","seconds":9000,"code":0,"cpus":2,"gpu":false}`+"\n", NewID(), time.Now().Add(-5*time.Hour).UTC().Format(time.RFC3339))
	f.Close()
	before, _ := os.ReadFile(s.ledger())

	for _, c := range []struct {
		days int
		on   string
		want string
	}{
		{0, "", "montage 510 3 [pc 310 2, vm 200 1]; a 100 1 [pc 100 1]; b 100 1 [vm 100 1]; null 9000 1 [vm 9000 1]"},
		{1, "", "montage 310 2 [pc 310 2]; a 100 1 [pc 100 1]; b 100 1 [vm 100 1]; null 9000 1 [vm 9000 1]"},
		{0, "vm", "montage 200 1 [vm 200 1]; b 100 1 [vm 100 1]; null 9000 1 [vm 9000 1]"},
		{1, "vm", "b 100 1 [vm 100 1]; null 9000 1 [vm 9000 1]"},
	} {
		st := stats(t, s, c.days, c.on)
		var got []string
		sum := Usage{}
		for _, l := range st.Labels {
			var ms []string
			n := 0
			for _, m := range l.Machines {
				ms = append(ms, fmt.Sprint(m.Name, " ", m.Seconds, " ", m.Runs))
				n += m.Runs
			}
			name := "null"
			if l.Name != nil {
				name = *l.Name
			}
			got = append(got, fmt.Sprintf("%s %g %d [%s]", name, l.Seconds, l.Runs, strings.Join(ms, ", ")))
			if n != l.Runs {
				t.Errorf("%s: %d runs, and %d on its machines", name, l.Runs, n)
			}
			sum.Runs, sum.Succeeded, sum.Failed, sum.Cancelled = sum.Runs+l.Runs, sum.Succeeded+l.Succeeded, sum.Failed+l.Failed, sum.Cancelled+l.Cancelled
			sum.Seconds += l.Seconds
		}
		if g := strings.Join(got, "; "); g != c.want {
			t.Errorf("days %d on %q:\n got %s\nwant %s", c.days, c.on, g, c.want)
		}
		if u := st.Total; sum.Runs != u.Runs || sum.Succeeded != u.Succeeded || sum.Failed != u.Failed || sum.Cancelled != u.Cancelled || sum.Seconds != u.Seconds {
			t.Errorf("the labels do not add up to the total: %+v %+v", sum, u)
		}
	}

	st := stats(t, s, 0, "")
	if m := st.Labels[0]; *m.CPUTime != 50 || m.Measured.CPU != 1 || m.Machines[1].CPUTime != nil || m.PeakMB != nil {
		t.Errorf("measures: %+v", m)
	}
	if o := st.String(); !strings.Contains(o, "\nLabels\n  montage                  8m30s of work, 2 of 3 succeeded, on pc, vm\n") || !strings.Contains(o, "  (no label)               2h30m of work") {
		t.Error(o)
	}
	if after, _ := os.ReadFile(s.ledger()); !bytes.Equal(before, after) {
		t.Error("the ledger was written again")
	}

	// The same fields as the total, and a name that is null rather than absent.
	var raw struct {
		Version int
		Total   map[string]any
		Labels  []map[string]any
	}
	b, _ := json.Marshal(st)
	json.Unmarshal(b, &raw)
	for _, l := range raw.Labels {
		m := l["machines"].([]any)[0].(map[string]any)
		for k := range raw.Total {
			_, a := l[k]
			_, b := m[k]
			if !a || !b {
				t.Error("missing:", k)
			}
		}
		if len(l) != len(raw.Total)+2 || len(m) != len(raw.Total)+1 {
			t.Errorf("%v", l)
		}
	}
	if v, ok := raw.Labels[3]["name"]; !ok || v != nil || raw.Version != 1 {
		t.Errorf("%s", b)
	}
}

func TestNoLabelNoSection(t *testing.T) {
	s := setup(t)
	machine(t, s, "pc", proto.Beat{})
	s.write([]run{{Job: NewID(), Attempt: 1, Machine: "pc", Started: time.Now()}})
	if o := stats(t, s, 0, "").String(); strings.Contains(o, "abel") {
		t.Error(o)
	}
	b, _ := json.Marshal(stats(t, s, 1, ""))
	if !strings.Contains(string(b), `"labels":[{"name":null,"runs":1,`) {
		t.Errorf("%s", b)
	}
	os.Remove(filepath.Join(s.Dir, "runs.jsonl"))
	if b, _ = json.Marshal(stats(t, s, 0, "")); !strings.Contains(string(b), `"labels":[]`) {
		t.Errorf("%s", b)
	}
}
