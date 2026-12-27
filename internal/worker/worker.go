package worker

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"math"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/PierreEbele/sparebox/internal/engine"
	"github.com/PierreEbele/sparebox/internal/prep"
	"github.com/PierreEbele/sparebox/internal/proto"
)

var (
	errCancelled = errors.New("cancelled")
	errOff       = errors.New("the machine was turned off")
	errTime      = errors.New("time limit reached")
	errSlept     = errors.New("this machine was asleep")
	errDisk      = errors.New("too much disk used")
	errStopped   = errors.New("stopped by the owner of the machine")
)

type running struct {
	ref    string
	job    proto.Job
	cancel context.CancelCauseFunc
	phase  string
	since  time.Time
	cgroup string
	box    string
	image  string
}

// slept is longer than anything the loop of serve waits for.
const slept = 30 * time.Second

type Worker struct {
	cfg     atomic.Pointer[Config]
	read    time.Time // when the settings were last changed
	e       *engine.Engine
	version string
	mu      sync.Mutex
	jobs    map[string]*running
	link    bool
	paused  string
	problem string
	nobox   string // why no box starts
	retry   chan struct{}
	load    load
	prep    sync.Mutex
	wg      sync.WaitGroup
	last    []byte
}

// Run serves the hub until ctx ends.
func Run(ctx context.Context, version string) error {
	c, err := Load()
	if err != nil {
		return err
	}
	l, err := os.OpenFile(file("lock"), os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return err
	}
	defer l.Close()
	if syscall.Flock(int(l.Fd()), syscall.LOCK_EX|syscall.LOCK_NB) != nil {
		return errors.New("already running")
	}
	exe, err := os.Executable()
	if err != nil {
		return err
	}
	e, err := engine.New(ctx, c.Engine, c.Instance, exe, Dir())
	if err != nil {
		return err
	}
	if err := e.Clean(ctx); err != nil {
		return err
	}
	os.RemoveAll(file("run"))
	if e.ImageID(ctx, c.Base) == "" {
		log.Print("fetching the base image")
		if err := e.Pull(ctx, c.Base); err != nil {
			return err
		}
		SetFlag("pulled", true)
	}
	w := &Worker{e: e, version: version, jobs: map[string]*running{}, retry: make(chan struct{}, 1)}
	w.cfg.Store(c)
	os.RemoveAll(file("stop"))
	defer os.Remove(file("status.json"))
	w.pruneImages(ctx)
	w.try(ctx) // before the hub hears "ready"
	go w.guardBox(ctx)
	go w.guardDisk(ctx)
	for ctx.Err() == nil {
		start := time.Now()
		err := w.serve(ctx)
		w.mu.Lock()
		w.link = false
		w.mu.Unlock()
		w.publish()
		if ctx.Err() == nil {
			wait := 15 * time.Second
			if errors.Is(err, errSlept) || time.Since(start) > time.Minute {
				wait = time.Second // it worked until now: a job may be waiting for this machine
			}
			log.Printf("hub: %v; trying again in %v", err, wait)
			select {
			case <-ctx.Done():
			case <-time.After(wait):
			}
		}
	}
	w.mu.Lock()
	for _, r := range w.jobs {
		r.cancel(errOff)
	}
	w.mu.Unlock()
	w.wg.Wait()
	bye, enough := context.WithTimeout(context.Background(), 5*time.Second)
	word := "rest" // the computer is stopping: the hub may wake it
	if Flag("off") {
		word = "bye"
	}
	w.conf().ask(bye, word, nil, nil)
	enough()
	clean, stop := context.WithTimeout(context.Background(), 30*time.Second)
	defer stop()
	return e.Clean(clean)
}

func (w *Worker) serve(ctx context.Context) error {
	ctx, stop := context.WithCancel(ctx)
	defer stop()
	x := w.conf().ssh(ctx, "serve")
	in, err := x.StdinPipe()
	if err != nil {
		return err
	}
	out, err := x.StdoutPipe()
	if err != nil {
		return err
	}
	var se bytes.Buffer
	x.Stderr = &se
	if err := x.Start(); err != nil {
		return err
	}
	lines := make(chan string)
	go func() {
		defer close(lines)
		for sc := bufio.NewScanner(out); sc.Scan(); {
			select {
			case lines <- sc.Text():
			case <-ctx.Done():
				return
			}
		}
	}()
	t := time.NewTicker(5 * time.Second)
	defer t.Stop()
	enc := json.NewEncoder(in)
	for beat, last := true, time.Now(); ; {
		// After a sleep the connection is often dead without knowing it. SSH would take 45 s to notice.
		now := time.Now()
		if now.Sub(last) > slept || now.Round(0).Sub(last.Round(0)) > slept {
			stop()
			x.Wait()
			return errSlept
		}
		last = now
		if beat {
			if err := enc.Encode(w.beat()); err != nil {
				stop()
				x.Wait()
				return fmt.Errorf("%w %s", err, strings.TrimSpace(se.String()))
			}
			w.publish()
			beat = false
		}
		select {
		case l, ok := <-lines:
			if !ok {
				err := x.Wait()
				return fmt.Errorf("%v %s", err, proto.Clean(strings.TrimSpace(se.String()), 200))
			}
			w.mu.Lock()
			w.link = true
			w.mu.Unlock()
			w.publish()
			verb, ref, _ := strings.Cut(l, " ")
			switch verb {
			case "offer":
				w.take(ctx, ref)
				beat = true
			case "cancel":
				w.mu.Lock()
				if r := w.jobs[ref]; r != nil {
					r.cancel(errCancelled)
				}
				w.mu.Unlock()
			}
		case <-t.C:
			beat = true
		case <-ctx.Done():
			stop()
			x.Wait()
			return ctx.Err()
		}
	}
}

func (w *Worker) conf() *Config { return w.cfg.Load() }

// reload applies new settings without touching the jobs already running.
func (w *Worker) reload() {
	i, err := os.Stat(file("config.json"))
	if err != nil || i.ModTime().Equal(w.read) {
		return
	}
	w.read = i.ModTime()
	c, err := Load()
	if err != nil {
		log.Printf("settings ignored: %v", err)
		return
	}
	old := w.conf()
	if c.Instance == old.Instance && c.Engine == old.Engine && c.Hub == old.Hub {
		w.cfg.Store(c)
	}
}

func (w *Worker) beat() proto.Beat {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.reload()
	b := proto.Beat{CPUs: w.conf().CPUs, MemoryMB: w.conf().MemoryMB, FreeMB: max(meminfo("MemAvailable")-512, 0), MaxMinutes: w.conf().MaxMinutes,
		GPU: w.conf().GPU, Tools: w.conf().Tools, Version: w.version, Arch: runtime.GOARCH}
	for n := range w.conf().Images {
		b.Images = append(b.Images, n)
	}
	slices.Sort(b.Images)
	var cg []string
	for ref, r := range w.jobs {
		b.Jobs = append(b.Jobs, ref)
		cg = append(cg, r.cgroup)
	}
	over := w.load.over(cg, w.conf().BusyAt)
	short, long := w.conf().room(diskGB(w.e.Root), freeGB(w.e.Root))
	w.problem = long
	if w.nobox != "" {
		w.problem = w.nobox
	}
	switch {
	case Flag("paused"):
		b.Paused = proto.PausedByOwner
	case w.nobox != "":
		b.Paused = proto.NoBox
	case short != "":
		b.Paused = short
	case over:
		b.Paused = "busy with other work"
	}
	w.paused = b.Paused
	return b
}

func (w *Worker) publish() {
	w.mu.Lock()
	defer w.mu.Unlock()
	s := Status{PID: os.Getpid(), Connected: w.link, Paused: w.paused, Problem: w.problem, Jobs: []Current{}}
	for _, r := range w.jobs {
		s.Jobs = append(s.Jobs, Current{ID: r.job.ID, Command: proto.Clean(r.job.Command, 200), Phase: r.phase, Since: r.since.Unix(), GPU: r.job.GPU,
			Ref: r.ref, Cgroup: r.cgroup, CPUs: r.job.CPUs, MemoryMB: r.job.MemoryMB})
	}
	slices.SortFunc(s.Jobs, func(a, b Current) int { return strings.Compare(a.ID, b.ID) })
	if b, _ := json.Marshal(s); !bytes.Equal(b, w.last) {
		w.last = b
		proto.WriteFile(file("status.json"), b, 0o600)
	}
}

// take accepts an offer. This machine's own limits always win over what the hub says.
func (w *Worker) take(parent context.Context, ref string) {
	ask, stop := context.WithTimeout(parent, 15*time.Second)
	defer stop()
	var out bytes.Buffer
	if err := w.conf().ask(ask, "job "+ref, nil, &out); err != nil {
		log.Printf("job %s: %v", ref, err)
		return
	}
	r := &running{ref: ref, since: time.Now(), phase: "starting"}
	err := json.Unmarshal(out.Bytes(), &r.job)
	if err == nil && (r.job.ID+fmt.Sprintf(".%d", r.job.Attempt) != ref || !proto.JobRE.MatchString(r.job.ID)) {
		err = errors.New("the hub sent another job")
	}
	w.mu.Lock()
	if err == nil {
		err = w.accept(&r.job)
	}
	ctx, cancel := context.WithCancelCause(context.Background()) // a job outlives a network cut
	r.cancel = cancel
	if err == nil {
		w.jobs[ref] = r
	}
	w.mu.Unlock()
	if err != nil {
		cancel(nil)
		w.conf().ask(ask, fmt.Sprintf("done %s %d", ref, proto.CodeUnavailable), strings.NewReader(err.Error()), nil)
		return
	}
	w.wg.Add(1)
	go func() {
		defer w.wg.Done()
		defer cancel(nil)
		w.work(ctx, r)
		w.mu.Lock()
		delete(w.jobs, ref)
		w.mu.Unlock()
		w.publish()
	}()
}

func (w *Worker) accept(j *proto.Job) error {
	cpus, mem := w.conf().CPUs, w.conf().MemoryMB
	for _, r := range w.jobs {
		cpus -= r.job.CPUs
		mem -= r.job.MemoryMB
		if j.GPU && r.job.GPU {
			return errors.New("the graphics card is taken")
		}
	}
	switch {
	case Flag("paused"):
		return errors.New(proto.PausedByOwner)
	case !(j.CPUs >= 0.1) || j.CPUs > cpus+1e-6 || math.IsNaN(j.CPUs) || j.MemoryMB < 64 || j.MemoryMB > mem:
		return errors.New("not enough room")
	case j.Minutes < 1 || j.Minutes > w.conf().MaxMinutes:
		return errors.New("too long for this machine")
	case j.GPU && !w.conf().GPU:
		return errors.New("this machine does not lend its graphics card")
	case j.Tools != "" && !w.conf().Tools:
		return errors.New("this machine does not install tools")
	case j.Image != "" && w.conf().Images[j.Image] == "":
		return errors.New("this machine does not lend that image")
	}
	return nil
}

func (w *Worker) phase(r *running, p string) {
	w.mu.Lock()
	r.phase = p
	w.mu.Unlock()
	w.publish()
}

func (w *Worker) work(ctx context.Context, r *running) {
	dir := file(filepath.Join("run", r.ref))
	if err := os.MkdirAll(dir, 0o700); err != nil {
		log.Print(err)
		return
	}
	defer os.RemoveAll(dir)
	sp, err := newSpool(filepath.Join(dir, "log"))
	if err != nil {
		log.Print(err)
		return
	}
	defer sp.f.Close()
	logCtx, stopLog := context.WithCancel(context.Background())
	defer stopLog()
	sent := make(chan struct{})
	go func() { defer close(sent); sp.send(logCtx, w.conf(), r.ref) }()

	log.Printf("job %s started", r.ref)
	r.box = "sparebox-" + w.conf().Instance + "-" + r.ref
	code, err := w.compute(ctx, r, sp, dir)
	used := ""
	cpu, peak := engine.Used(r.cgroup)
	if cpu != nil {
		used += fmt.Sprintf(" cpu=%.3f", *cpu)
	}
	if peak != nil {
		used += fmt.Sprintf(" mem=%d", *peak)
	}
	w.e.Remove(r.box)
	why := ""
	if err != nil {
		why = err.Error()
		switch {
		case errors.Is(err, errCancelled), errors.Is(err, errStopped):
			code = proto.CodeCancelled
		case errors.Is(err, errTime):
			code = proto.CodeTimeout
		case errors.Is(err, errDisk):
			code = proto.CodeDisk
		default:
			code = proto.CodeUnavailable
		}
		sp.say("stopped: %s", why)
	}
	log.Printf("job %s ended with code %d %s", r.ref, code, why)
	remember(Past{ID: r.job.ID, Command: proto.Clean(r.job.Command, 200), Start: r.since.Unix(), End: time.Now().Unix(), Code: code, Reason: why})
	sp.close()
	patience := 10 * time.Minute
	if errors.Is(err, errOff) {
		patience = 8 * time.Second
	}
	end, stop := context.WithTimeout(context.Background(), patience)
	defer stop()
	select {
	case <-sent:
	case <-time.After(min(patience/2, time.Minute)):
	}
	stopLog()
	if err := w.conf().insist(end, func() error {
		return w.conf().ask(end, fmt.Sprintf("done %s %d%s", r.ref, code, used), strings.NewReader(why), nil)
	}); err != nil {
		log.Printf("job %s: could not tell the hub: %v", r.ref, err)
	}
}

func (w *Worker) compute(ctx context.Context, r *running, sp *spool, dir string) (int, error) {
	j := &r.job
	image, err := w.image(ctx, r, sp, dir)
	if err != nil {
		return 0, err
	}
	stopped := func(err error) error {
		if ctx.Err() != nil {
			return context.Cause(ctx)
		}
		return err
	}
	w.phase(r, "receiving files")
	env := []string{fmt.Sprintf("SPAREBOX_PART=%d", max(j.Part, 1)), fmt.Sprintf("SPAREBOX_PARTS=%d", max(j.Parts, 1))}
	if j.Item != "" {
		env = append(env, "SPAREBOX_ITEM="+j.Item)
	}
	if err := w.e.Start(ctx, engine.Box{Name: r.box, Image: image, CPUs: j.CPUs, MemoryMB: j.MemoryMB, GPU: j.GPU, Env: env}); err != nil {
		select {
		case w.retry <- struct{}{}: // this job only, or every one?
		default:
		}
		return 0, stopped(err)
	}
	cg := w.e.Cgroup(ctx, r.box)
	w.mu.Lock()
	r.cgroup, r.image = cg, image
	w.mu.Unlock()
	w.publish()

	// Files go straight into the box: nothing is written elsewhere on this machine.
	if err := w.pipeIn(ctx, r); err != nil {
		return 0, stopped(err)
	}
	w.phase(r, "computing")
	run, done := context.WithTimeoutCause(ctx, time.Duration(j.Minutes)*time.Minute, errTime)
	code, err := w.e.Exec(run, r.box, nil, nil, sp, sp, "bash", "-c", firstToGo, "bash", j.Command)
	cause := context.Cause(run)
	done()
	if cause != nil {
		return 0, cause
	}
	if err != nil {
		return 0, err
	}
	if b, _ := os.ReadFile(cg + "/memory.events"); cg != "" && code != 0 && killed(string(b)) {
		sp.say("the job ran out of memory: ask for more with -m (it had %d MB)", j.MemoryMB)
	}
	if len(j.Outputs) > 0 {
		w.phase(r, "sending results")
		if err := w.pipeOut(ctx, r, sp); err != nil {
			return 0, stopped(err)
		}
	}
	return code, stopped(nil)
}

// firstToGo makes the job the one that Linux kills when the box has no memory left. Without it, Linux
// often took the program that holds the box as well, and the results and the reason went with it.
const firstToGo = `echo 1000 2>/dev/null > /proc/self/oom_score_adj; exec bash -c "$1"`

func killed(events string) bool {
	for _, l := range strings.Split(events, "\n") {
		if v, ok := strings.CutPrefix(l, "oom_kill "); ok && v != "0" {
			return true
		}
	}
	return false
}

func (w *Worker) pipeIn(ctx context.Context, r *running) error {
	pr, pw := io.Pipe()
	got := make(chan error, 1)
	go func() {
		err := w.conf().ask(ctx, "input "+r.ref, nil, pw)
		pw.CloseWithError(err)
		got <- err
	}()
	var se bytes.Buffer
	code, err := w.e.Exec(ctx, r.box, nil, pr, nil, &se, w.e.Self(), "box-untar")
	pr.CloseWithError(io.ErrClosedPipe)
	if e := <-got; e != nil && err == nil && code == 0 {
		return e
	}
	if err == nil && code != 0 {
		err = fmt.Errorf("receiving files: %s", proto.Clean(strings.TrimSpace(se.String()), 200))
	}
	return err
}

func (w *Worker) pipeOut(ctx context.Context, r *running, sp *spool) error {
	limit, stop := context.WithTimeout(ctx, time.Hour)
	defer stop()
	return w.conf().insist(limit, func() error {
		pr, pw := io.Pipe()
		made := make(chan error, 1)
		go func() {
			code, err := w.e.Exec(limit, r.box, nil, nil, pw, sp, append([]string{w.e.Self(), "box-tar"}, r.job.Outputs...)...)
			if err == nil && code != 0 {
				err = fmt.Errorf("%w: reading the results failed", errRefused)
			}
			pw.CloseWithError(err)
			made <- err
		}()
		err := w.conf().ask(limit, "output "+r.ref, pr, nil)
		pr.CloseWithError(io.ErrClosedPipe)
		if e := <-made; errors.Is(e, errRefused) {
			return e
		}
		return err
	})
}

// try notes whether a box starts at all.
func (w *Worker) try(ctx context.Context) {
	err := w.e.Try(ctx, w.conf().Base)
	if ctx.Err() != nil {
		return
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	old := w.nobox
	if w.nobox = ""; err != nil {
		w.nobox = err.Error()
	}
	switch {
	case w.nobox == old:
	case err != nil:
		log.Printf("cannot start a box: %v", err)
	default:
		log.Print("boxes start again")
	}
}

// guardBox tries again after a failure, until it works: the owner may be repairing it.
func (w *Worker) guardBox(ctx context.Context) {
	t := time.NewTicker(30 * time.Second)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-w.retry:
			w.try(ctx)
		case <-t.C:
			w.mu.Lock()
			bad := w.nobox != ""
			w.mu.Unlock()
			if bad {
				w.try(ctx)
			}
		}
	}
}

// guardDisk protects the machine: a job that writes too much is stopped.
func (w *Worker) guardDisk(ctx context.Context) {
	t := time.NewTicker(2 * time.Second)
	defer t.Stop()
	ref, checked := freeGB(w.e.Root), time.Now()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
		free := freeGB(w.e.Root)
		w.mu.Lock()
		var rs []*running
		for _, r := range w.jobs {
			if _, err := os.Stat(stopFile(r.ref)); err == nil {
				os.Remove(stopFile(r.ref))
				r.cancel(errStopped)
			}
			rs = append(rs, r)
		}
		w.mu.Unlock()
		if len(rs) == 0 {
			ref, checked = free, time.Now()
			continue
		}
		low := free < float64(w.conf().MinFreeGB)
		// Measuring is slow, so it is done when the disk moved enough to matter, or once a minute.
		if !low && ref-free < float64(w.conf().DiskGB)/10 && time.Since(checked) < time.Minute {
			continue
		}
		ref, checked = free, time.Now()
		var worst *running
		var most int64 = -1
		for _, r := range rs {
			w.mu.Lock()
			image, phase := r.image, r.phase
			w.mu.Unlock()
			if image == "" { // still installing tools
				if low && phase == "installing tools" && most < 0 {
					worst = r
				}
				continue
			}
			mb, err := w.e.DiskMB(ctx, r.box, image)
			if err != nil {
				continue
			}
			if mb > w.conf().DiskGB<<10 {
				r.cancel(errDisk)
			}
			if mb > most {
				worst, most = r, mb
			}
		}
		if low && worst != nil {
			log.Printf("disk almost full: stopping job %s", worst.ref)
			worst.cancel(errDisk)
		}
	}
}

func (w *Worker) image(ctx context.Context, r *running, sp *spool, dir string) (string, error) {
	base := w.conf().Base
	if r.job.Image != "" {
		base = w.conf().Images[r.job.Image]
	}
	id := w.e.ImageID(ctx, base)
	if id == "" {
		return "", fmt.Errorf("image %s is missing on this machine", base)
	}
	rec, err := prep.Parse(r.job.Tools)
	if err != nil {
		return "", err
	}
	if rec.Empty() {
		return base, nil
	}
	w.phase(r, "installing tools")
	w.prep.Lock() // one installation at a time
	defer w.prep.Unlock()
	if ctx.Err() != nil {
		return "", context.Cause(ctx)
	}
	tag := w.toolsTag(rec.Hash(id))
	if w.e.ImageID(ctx, tag) == "" {
		sp.say("first use of these tools here: installing them (kept for next time)")
		mem := min(max(r.job.MemoryMB, 1024), w.conf().MemoryMB)
		if err := prep.Build(ctx, w.e, rec, base, tag, r.box+"-prep", dir, r.job.CPUs, mem, sp); err != nil {
			return "", err
		}
		sp.say("tools ready")
	}
	w.touchImage(ctx, tag)
	return tag, nil
}

func (w *Worker) toolsTag(h string) string {
	return "localhost/sparebox-tools-" + w.conf().Instance + ":" + h
}

type cached struct {
	Used time.Time `json:"used"`
	MB   int64     `json:"mb"`
}

func cache() map[string]cached {
	m := map[string]cached{}
	b, _ := os.ReadFile(file("images.json"))
	json.Unmarshal(b, &m)
	return m
}

func (w *Worker) touchImage(ctx context.Context, tag string) {
	m := cache()
	m[tag] = cached{time.Now(), w.e.ImageMB(ctx, tag)}
	b, _ := json.Marshal(m)
	proto.WriteFile(file("images.json"), b, 0o600)
	w.prune(ctx, tag)
}

func (w *Worker) pruneImages(ctx context.Context) { w.prune(ctx, "") }

// prune forgets tools unused for two weeks, then the oldest ones above the size limit.
func (w *Worker) prune(ctx context.Context, keep string) {
	m := cache()
	tags := make([]string, 0, len(m))
	var total int64
	for t, c := range m {
		tags = append(tags, t)
		total += c.MB
	}
	slices.SortFunc(tags, func(a, b string) int { return m[a].Used.Compare(m[b].Used) })
	for _, t := range tags {
		if t == keep || time.Since(m[t].Used) < 14*24*time.Hour && total <= w.conf().CacheGB<<10 {
			continue
		}
		if w.e.ImageID(ctx, t) == "" || w.e.RemoveImage(ctx, t) == nil { // refused while in use
			total -= m[t].MB
			delete(m, t)
		}
	}
	b, _ := json.Marshal(m)
	proto.WriteFile(file("images.json"), b, 0o600)
}
