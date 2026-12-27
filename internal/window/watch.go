package window

import (
	"math"
	"os/exec"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/PierreEbele/sparebox/internal/engine"
	"github.com/PierreEbele/sparebox/internal/proto"
	"github.com/PierreEbele/sparebox/internal/worker"
)

const (
	Every  = 2 * time.Second
	points = 150              // five minutes
	burst  = 20 * time.Second // jobs often follow one another
)

type Job struct {
	Ref      string  `json:"ref"`
	Command  string  `json:"command"`
	Phase    string  `json:"phase"`
	Since    int64   `json:"since"`
	GPU      bool    `json:"gpu"`
	CPUs     float64 `json:"cpus"`
	MemoryMB int64   `json:"memory_mb"`
	UsedCPU  float64 `json:"used_cpu"`
	UsedMB   int64   `json:"used_mb"`
}

type State struct {
	Lang     string        `json:"lang"`
	Name     string        `json:"name"`
	Now      int64         `json:"now"`
	State    string        `json:"state"` // off, stopped, looking, paused, ready
	Paused   string        `json:"paused"`
	ByOwner  bool          `json:"by_owner"`
	Jobs     []Job         `json:"jobs"`
	Recent   []worker.Past `json:"recent"`
	CPUs     float64       `json:"cpus"`
	MemoryMB int64         `json:"memory_mb"`
	GPU      bool          `json:"gpu"`
	MaxCPUs  int           `json:"max_cpus"`
	MaxMB    int64         `json:"max_mb"`
	Card     bool          `json:"card"`

	// What all jobs used together, one point every two seconds, the last one Age seconds ago.
	CPUPast []float64 `json:"cpu_past"` // cores
	MemPast []float64 `json:"mem_past"` // MB
	GPUPast []float64 `json:"gpu_past"` // percent
	Age     int64     `json:"age"`
}

// UsedCPU is what all jobs use now, in cores.
func (s *State) UsedCPU() (n float64) {
	for _, j := range s.Jobs {
		n += j.UsedCPU
	}
	return n
}

type sample struct {
	cpu, cores float64
	mb         int64
	at         time.Time
}

// Watcher follows the service, and remembers what the jobs used in the last minutes.
type Watcher struct {
	mu            sync.Mutex
	card          bool
	jobs          map[string]sample
	last          time.Time
	cpu, mem, gpu []float64
	latest        atomic.Pointer[State]
}

// Last is the last state seen. It never waits.
func (w *Watcher) Last() *State { return w.latest.Load() }

func NewWatcher() *Watcher {
	w := &Watcher{card: engine.HasNvidia(), jobs: map[string]sample{}}
	w.Look() // two looks are needed to tell how much processor is used
	return w
}

func push(v []float64, x float64) []float64 {
	v = append(v, math.Round(x*100)/100)
	return v[max(0, len(v)-points):]
}

// Look can be called at any time: it measures again only when enough time has passed.
func (w *Watcher) Look() (*State, error) {
	c, err := worker.Load()
	if err != nil {
		return nil, err
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	now := time.Now()
	st := &State{Lang: "en", Name: c.Name, Now: now.Unix(), State: "ready", ByOwner: worker.Flag("paused"), Jobs: []Job{},
		CPUs: c.CPUs, MemoryMB: c.MemoryMB, GPU: c.GPU, MaxCPUs: runtime.NumCPU(), MaxMB: worker.TotalMB(), Card: w.card}
	if French() {
		st.Lang = "fr"
	}
	h := worker.History()
	st.Recent = h[:min(len(h), 6)]
	r := worker.ReadStatus()
	switch {
	case worker.Flag("off"):
		st.State = "off"
	case r == nil:
		st.State = "stopped"
	case !r.Connected:
		st.State = "looking"
	case st.ByOwner:
		st.State = "paused"
	case r.Paused != "" && r.Paused != proto.PausedByOwner:
		st.State, st.Paused = "paused", r.Paused
	}
	if r != nil {
		w.measure(st, r.Jobs, now)
	}
	st.CPUPast, st.MemPast, st.GPUPast = append([]float64{}, w.cpu...), append([]float64{}, w.mem...), append([]float64{}, w.gpu...)
	if !w.last.IsZero() {
		st.Age = int64(now.Sub(w.last).Seconds())
	}
	w.latest.Store(st)
	return st, nil
}

func (w *Watcher) measure(st *State, jobs []worker.Current, now time.Time) {
	due := now.Sub(w.last) > Every*3/4
	seen, ready, card := map[string]sample{}, false, false
	var cores, mb float64
	for _, j := range jobs {
		s, known := w.jobs[j.Ref]
		if !known || due {
			cpu, m := j.Usage()
			n := sample{cpu: cpu, mb: m, at: now}
			if known && cpu >= s.cpu && s.cpu > 0 {
				n.cores = (cpu - s.cpu) / now.Sub(s.at).Seconds()
				ready = true
			}
			s = n
		}
		seen[j.Ref] = s
		cores, mb, card = cores+s.cores, mb+float64(s.mb), card || j.GPU
		st.Jobs = append(st.Jobs, Job{Ref: j.Ref, Command: j.Command, Phase: j.Phase, Since: j.Since, GPU: j.GPU, CPUs: j.CPUs, MemoryMB: j.MemoryMB,
			UsedCPU: math.Round(s.cores*10) / 10, UsedMB: s.mb})
	}
	w.jobs = seen
	if !due || !ready {
		return
	}
	if now.Sub(w.last) > burst {
		w.cpu, w.mem, w.gpu = nil, nil, nil
	}
	w.last = now
	w.cpu, w.mem = push(w.cpu, cores), push(w.mem, mb)
	if !card {
		w.gpu = nil
	} else if n, err := cardUse(); err == nil {
		w.gpu = push(w.gpu, n)
	}
}

func cardUse() (float64, error) {
	b, err := exec.Command("timeout", "2", "nvidia-smi", "--query-gpu=utilization.gpu", "--format=csv,noheader,nounits").Output()
	if err != nil {
		return 0, err
	}
	l, _, _ := strings.Cut(string(b), "\n")
	return strconv.ParseFloat(strings.TrimSpace(l), 64)
}
