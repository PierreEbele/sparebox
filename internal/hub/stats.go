package hub

import (
	"bytes"
	"cmp"
	"encoding/json"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/PierreEbele/sparebox/internal/proto"
)

// run is one line of the ledger: one job that one machine started, whatever its end. It never says
// what the job was, apart from the label that its owner may have chosen. A measure that nobody took is absent, which is not the same as zero.
type run struct {
	Job       string    `json:"job"`
	Attempt   int       `json:"attempt"`
	Machine   string    `json:"machine"`
	Label     string    `json:"label,omitempty"`
	Started   time.Time `json:"started"`
	Seconds   float64   `json:"seconds"`
	Wait      *float64  `json:"wait_seconds,omitempty"`
	Code      int       `json:"code"`
	CPUs      float64   `json:"cpus"`
	GPU       bool      `json:"gpu"`
	CPUSecond *float64  `json:"cpu_seconds,omitempty"`
	PeakMB    *int64    `json:"memory_peak_mb,omitempty"`
	Sent      *int64    `json:"sent_bytes,omitempty"`
	Received  *int64    `json:"received_bytes,omitempty"`
	Woken     *bool     `json:"woken,omitempty"`
}

func (r *run) key() string    { return r.Job + "." + strconv.Itoa(r.Attempt) }
func (r *run) end() time.Time { return r.Started.Add(time.Duration(r.Seconds * float64(time.Second))) }

func (s *Store) ledger() string { return filepath.Join(s.Dir, "runs.jsonl") }

func tenth(d time.Duration) float64 { return math.Round(max(d.Seconds(), 0)*10) / 10 }

// Ran tells whether a machine really started a finished job. A job cancelled while it was offered has
// the time of the offer as its start.
func Ran(j *proto.Job) bool {
	return j.RunsOn != "" && j.Attempt > 0 && !j.Started.IsZero() && j.Started.Sub(j.Offered) > time.Millisecond
}

func runOf(j *proto.Job) run {
	r := run{Job: j.ID, Attempt: j.Attempt, Machine: j.RunsOn, Label: j.Label, Started: j.Started.UTC().Round(time.Millisecond), Seconds: tenth(j.Ended.Sub(j.Started)),
		Code: j.Code, CPUs: j.CPUs, GPU: j.GPU, CPUSecond: j.CPUSeconds, PeakMB: j.PeakMB, Sent: j.Sent, Received: j.Received, Woken: j.Woken}
	since := j.Created
	if j.Requeued.After(since) {
		since = j.Requeued
	}
	// Before the ledger, nothing told when a lost job went back to the queue.
	if j.Woken != nil || j.Attempt == 1 || !j.Retry {
		w := tenth(j.Started.Sub(since))
		r.Wait = &w
	}
	return r
}

// record writes one finished run down. Call it with the lock held.
func (s *Store) record(j *proto.Job) {
	if _, err := os.Stat(s.ledger()); err != nil {
		s.catchUp(nil)
	}
	s.write([]run{runOf(j)})
}

func (s *Store) write(rs []run) {
	f, err := os.OpenFile(s.ledger(), os.O_CREATE|os.O_RDWR|os.O_APPEND, 0o600)
	if err != nil {
		return
	}
	defer f.Close()
	var b bytes.Buffer
	last := []byte{'\n'}
	if i, err := f.Stat(); err == nil && i.Size() > 0 {
		f.ReadAt(last, i.Size()-1)
	}
	if last[0] != '\n' { // cut by a full disk or a crash
		b.WriteByte('\n')
	}
	for _, r := range rs {
		l, err := json.Marshal(r)
		if err == nil {
			b.Write(append(l, '\n'))
		}
	}
	f.Write(b.Bytes())
}

// runs reads the ledger. A run written twice, by a crash at the wrong time, counts once.
func (s *Store) runs() ([]run, error) {
	b, err := os.ReadFile(s.ledger())
	if err != nil && !os.IsNotExist(err) {
		return nil, err
	}
	var out []run
	seen := map[string]bool{}
	for l := range bytes.Lines(b) {
		var r run
		if json.Unmarshal(l, &r) != nil || r.Machine == "" || seen[r.key()] {
			continue
		}
		seen[r.key()] = true
		out = append(out, r)
	}
	return out, nil
}

// catchUp adds the finished jobs that the ledger does not have: those from before it existed.
func (s *Store) catchUp(have []run) []run {
	seen := map[string]bool{}
	for _, r := range have {
		seen[r.key()] = true
	}
	var add []run
	for _, j := range append(s.History(math.MaxInt), s.Jobs()...) {
		if j.Status != proto.Finished || !Ran(j) {
			continue
		}
		if r := runOf(j); !seen[r.key()] {
			seen[r.key()] = true
			add = append(add, r)
		}
	}
	slices.SortFunc(add, func(a, b run) int { return a.Started.Compare(b.Started) })
	s.write(add)
	return add
}

// Usage sums runs up. In JSON, every field is always there: null means that nothing was measured.
type Usage struct {
	Runs      int      `json:"runs"`
	Succeeded int      `json:"succeeded"`
	Failed    int      `json:"failed"`
	Cancelled int      `json:"cancelled"`
	GPURuns   int      `json:"gpu_runs"`
	Seconds   float64  `json:"seconds"`
	Wait      *float64 `json:"wait_seconds_average"`
	CPUTime   *float64 `json:"cpu_seconds"`
	CPU       *float64 `json:"cpu_percent"`
	PeakMB    *int64   `json:"memory_peak_mb"`
	Sent      *int64   `json:"sent_bytes"`
	Received  *int64   `json:"received_bytes"`
	Wakes     *int     `json:"wakes"`
	Longest   *Longest `json:"longest"`
	Measured  Measured `json:"measured"`

	lent, wait float64
}

type Longest struct {
	Job     string    `json:"job"`
	Machine string    `json:"machine"`
	Started time.Time `json:"started"`
	Seconds float64   `json:"seconds"`
}

// Measured tells on how many runs each figure stands.
type Measured struct {
	Wait   int `json:"wait"`
	CPU    int `json:"cpu"`
	Memory int `json:"memory"`
	Data   int `json:"data"`
	Wakes  int `json:"wakes"`
}

type MachineUsage struct {
	Name string `json:"name"`
	Usage
}

// LabelUsage has no name for the runs without a label. Its machines are those that had such a run.
type LabelUsage struct {
	Name *string `json:"name"`
	Usage
	Machines []MachineUsage `json:"machines"`
}

type Stats struct {
	Version  int            `json:"version"`
	Days     *int           `json:"days"`
	From     *time.Time     `json:"from"`
	To       time.Time      `json:"to"`
	Labels   []LabelUsage   `json:"labels"`
	Machines []MachineUsage `json:"machines"`
	Total    Usage          `json:"total"`
}

func plus[T int | int64 | float64](p **T, v T) {
	if *p == nil {
		*p = new(T)
	}
	**p += v
}

func (u *Usage) add(r *run) {
	u.Runs++
	switch r.Code {
	case 0:
		u.Succeeded++
	case proto.CodeCancelled:
		u.Cancelled++
	default:
		u.Failed++
	}
	if r.GPU {
		u.GPURuns++
	}
	u.Seconds += r.Seconds
	if r.Wait != nil {
		u.Measured.Wait++
		u.wait += *r.Wait
	}
	if r.CPUSecond != nil {
		u.Measured.CPU++
		plus(&u.CPUTime, *r.CPUSecond)
		u.lent += r.CPUs * r.Seconds
	}
	if r.PeakMB != nil {
		u.Measured.Memory++
		if u.PeakMB == nil || *u.PeakMB < *r.PeakMB {
			v := *r.PeakMB
			u.PeakMB = &v
		}
	}
	if r.Sent != nil && r.Received != nil {
		u.Measured.Data++
		plus(&u.Sent, *r.Sent)
		plus(&u.Received, *r.Received)
	}
	if r.Woken != nil {
		u.Measured.Wakes++
		n := 0
		if *r.Woken {
			n = 1
		}
		plus(&u.Wakes, n)
	}
	if u.Longest == nil || r.Seconds > u.Longest.Seconds {
		u.Longest = &Longest{r.Job, r.Machine, r.Started, r.Seconds}
	}
}

func (u *Usage) close() {
	round := func(v float64) float64 { return math.Round(v*10) / 10 }
	u.Seconds = round(u.Seconds)
	if u.Measured.Wait > 0 {
		v := round(u.wait / float64(u.Measured.Wait))
		u.Wait = &v
	}
	if u.CPUTime != nil {
		*u.CPUTime = round(*u.CPUTime)
		if u.lent > 0 {
			v := round(min(*u.CPUTime/u.lent*100, 100))
			u.CPU = &v
		}
	}
}

// labels sums runs up by label, then by machine. The most work comes first, and no label comes last.
func labels(rs []*run) []LabelUsage {
	out := []LabelUsage{}
	for _, r := range rs {
		i := slices.IndexFunc(out, func(l LabelUsage) bool { return l.name() == r.Label })
		if i < 0 {
			i = len(out)
			out = append(out, LabelUsage{})
			if r.Label != "" {
				out[i].Name = &r.Label
			}
		}
		l := &out[i]
		k := slices.IndexFunc(l.Machines, func(m MachineUsage) bool { return m.Name == r.Machine })
		if k < 0 {
			k = len(l.Machines)
			l.Machines = append(l.Machines, MachineUsage{Name: r.Machine})
		}
		l.add(r)
		l.Machines[k].add(r)
	}
	for i := range out {
		out[i].close()
		ms := out[i].Machines
		for k := range ms {
			ms[k].close()
		}
		slices.SortFunc(ms, func(a, b MachineUsage) int {
			return cmp.Or(cmp.Compare(b.Seconds, a.Seconds), cmp.Compare(a.Name, b.Name))
		})
	}
	slices.SortFunc(out, func(a, b LabelUsage) int {
		if (a.Name == nil) != (b.Name == nil) {
			return map[bool]int{true: 1, false: -1}[a.Name == nil]
		}
		return cmp.Or(cmp.Compare(b.Seconds, a.Seconds), cmp.Compare(a.name(), b.name()))
	})
	return out
}

// name is empty for the runs without a label.
func (l *LabelUsage) name() string {
	if l.Name == nil {
		return ""
	}
	return *l.Name
}

// Stats sums up the runs that ended in the last days (all of them for 0), for one machine or for each.
func (s *Store) Stats(days int, only string) (*Stats, error) {
	var rs []run
	err := s.Lock(func() (err error) {
		if rs, err = s.runs(); err == nil {
			rs = append(rs, s.catchUp(rs)...)
		}
		return err
	})
	if err != nil {
		return nil, err
	}
	now := time.Now()
	st := &Stats{Version: 1, To: now.UTC().Round(time.Second), Machines: []MachineUsage{}}
	if days > 0 {
		from := now.AddDate(0, 0, -days).UTC().Round(time.Second)
		st.Days, st.From = &days, &from
	}
	at := map[string]int{}
	name := func(n string) *Usage {
		i, ok := at[n]
		if !ok {
			i = len(st.Machines)
			at[n] = i
			st.Machines = append(st.Machines, MachineUsage{Name: n})
		}
		return &st.Machines[i].Usage
	}
	for _, m := range s.Machines() {
		if only == "" || only == m.Name {
			name(m.Name)
		}
	}
	var kept []*run
	for i := range rs {
		r := &rs[i]
		if only != "" && r.Machine != only {
			continue
		}
		u := name(r.Machine) // also one that was removed since
		if days > 0 && r.end().Before(*st.From) {
			continue
		}
		if days == 0 && (st.From == nil || r.Started.Before(*st.From)) {
			t := r.Started
			st.From = &t
		}
		u.add(r)
		st.Total.add(r)
		kept = append(kept, r)
	}
	if only != "" && len(st.Machines) == 0 {
		return nil, fmt.Errorf("unknown machine %q", only)
	}
	for i := range st.Machines {
		st.Machines[i].close()
	}
	st.Total.close()
	st.Labels = labels(kept)
	return st, nil
}

func (st *Stats) String() string {
	var b strings.Builder
	switch {
	case st.Days != nil:
		fmt.Fprintf(&b, "Last %d %s\n", *st.Days, map[bool]string{true: "day", false: "days"}[*st.Days == 1])
	case st.From != nil:
		fmt.Fprintf(&b, "Since %s\n", st.From.Local().Format("2006-01-02"))
	default:
		return "No run yet.\n"
	}
	for i := range st.Machines {
		st.Machines[i].show(&b, st.Machines[i].Name)
	}
	if len(st.Machines) > 1 {
		st.Total.show(&b, "Total")
	}
	st.showLabels(&b)
	return b.String()
}

// showLabels gives one line to each label, and says nothing when nobody uses them.
func (st *Stats) showLabels(b *strings.Builder) {
	if len(st.Labels) == 0 || st.Labels[0].Name == nil {
		return
	}
	b.WriteString("\nLabels\n")
	for i := range st.Labels {
		l := &st.Labels[i]
		var on []string
		for _, m := range l.Machines {
			on = append(on, m.Name)
		}
		fmt.Fprintf(b, "  %-24s %s of work, %d of %d succeeded, on %s\n", cmp.Or(l.name(), "(no label)"), span(l.Seconds), l.Succeeded, l.Runs, strings.Join(on, ", "))
	}
}

func (u *Usage) show(b *strings.Builder, name string) {
	fmt.Fprintf(b, "\n%s\n", name)
	line := func(k, f string, a ...any) { fmt.Fprintf(b, "  %-10s %s\n", k, fmt.Sprintf(f, a...)) }
	if u.Runs == 0 {
		line("runs", "0")
		return
	}
	// of tells when a figure does not stand on every run.
	of := func(n int) string {
		if n == u.Runs {
			return ""
		}
		return fmt.Sprintf(" (measured on %d of %d runs)", n, u.Runs)
	}
	ends := []string{fmt.Sprintf("%d succeeded (%d%%)", u.Succeeded, u.Succeeded*100/u.Runs)}
	if u.Failed > 0 {
		ends = append(ends, fmt.Sprintf("%d failed", u.Failed))
	}
	if u.Cancelled > 0 {
		ends = append(ends, fmt.Sprintf("%d cancelled", u.Cancelled))
	}
	line("runs", "%d: %s", u.Runs, strings.Join(ends, ", "))
	line("work", "%s, the longest %s (%s)", span(u.Seconds), span(u.Longest.Seconds), u.Longest.Job)
	if u.Wait != nil {
		line("queue", "%s of wait on average%s", span(*u.Wait), of(u.Measured.Wait))
	}
	if u.CPU != nil {
		line("processor", "%.0f%% of the cores given to the runs, on average%s", *u.CPU, of(u.Measured.CPU))
	} else {
		line("processor", "not measured")
	}
	if u.PeakMB != nil {
		line("memory", "%s at the highest%s", amount(*u.PeakMB<<20), of(u.Measured.Memory))
	} else {
		line("memory", "not measured")
	}
	if u.Sent != nil {
		line("data", "%s sent, %s received%s", amount(*u.Sent), amount(*u.Received), of(u.Measured.Data))
	} else {
		line("data", "not measured")
	}
	if u.Wakes != nil {
		line("wake-ups", "%d%s", *u.Wakes, of(u.Measured.Wakes))
	} else {
		line("wake-ups", "not measured")
	}
	if u.GPURuns > 0 {
		line("graphics", "%d runs asked for the card", u.GPURuns)
	}
}

func span(s float64) string {
	n := int(math.Round(s))
	switch {
	case n < 60:
		return fmt.Sprintf("%ds", n)
	case n < 3600:
		return fmt.Sprintf("%dm%02ds", n/60, n%60)
	}
	return fmt.Sprintf("%dh%02dm", n/3600, n/60%60)
}

func amount(n int64) string {
	switch {
	case n >= 1<<30:
		return fmt.Sprintf("%.1f GB", float64(n)/(1<<30))
	case n >= 1<<20:
		return fmt.Sprintf("%.0f MB", float64(n)/(1<<20))
	}
	return fmt.Sprintf("%d KB", (n+1023)>>10)
}
