// Package client submits jobs on the hub, for the command line and for agents.
package client

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"time"

	"github.com/PierreEbele/sparebox/internal/hub"
	"github.com/PierreEbele/sparebox/internal/pack"
	"github.com/PierreEbele/sparebox/internal/prep"
	"github.com/PierreEbele/sparebox/internal/proto"
)

// Request is what someone asks for. The defaults of the hub fill what is left empty: an image, a limit
// at zero, and the two answers that may be nil.
type Request struct {
	proto.Job             // what to run
	Exclude      []string // more patterns to leave out
	Split        int      // number of parts
	Each         string   // one part per file matching this pattern
	NoTools      bool     // ignore the list of tools of the project
	Attached     bool     // give up if this process dies
	Queue        bool     // wait even if no machine is there
	GiveUp       bool     // do not wait for machines that are all off
	AskRetry     *bool
	AskThird     *bool   // allow machines that belong to someone else
	Private      bool    // never on such a machine, whatever the rest says
	AskLabel     *string // what the job is for. The file of the project says it when this is nil
	toolsInPlace bool
}

type Sent struct {
	ID      string // of the job, or of the group
	Jobs    []string
	Bytes   int64
	LeftOut []string // secrets and ignored files
	Waking  []string // sleeping machines that are being woken
	NoLabel string   // why the label of the project was left aside
}

const maxParts = 500

// ThirdPartyFile, at the root of a project, allows machines that belong to someone else.
const ThirdPartyFile = "sparebox.third-party"

// PrivateFile keeps a project, and everything inside, on the machines of the user. It wins over all the rest.
const PrivateFile = "sparebox.private"

// private looks in the folder and above it: a part of a private project is private.
func private(dir string) bool {
	for {
		if _, err := os.Lstat(filepath.Join(dir, PrivateFile)); !errors.Is(err, os.ErrNotExist) {
			return true // also when nobody can tell
		}
		up := filepath.Dir(dir)
		if up == dir {
			return false
		}
		dir = up
	}
}

// LabelFile, at the root of the folder, holds the label of its jobs.
const LabelFile = "sparebox.label"

const maxLabelFile = 1 << 10

const labelRule = "a label is 1 to 24 characters among a-z, 0-9 and -"

func label(v string) (string, error) {
	if v = strings.TrimSpace(v); !proto.LabelRE.MatchString(v) {
		return "", errors.New(labelRule)
	}
	return v, nil
}

// labelOf reads the label of a folder. Opening a link or waiting on a pipe is out of the question: the
// folder may come from anyone.
func labelOf(dir string) (string, error) {
	f, err := os.OpenFile(filepath.Join(dir, LabelFile), os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	switch {
	case errors.Is(err, os.ErrNotExist):
		return "", nil
	case errors.Is(err, syscall.ELOOP):
		return "", errors.New("it is a link")
	case err != nil:
		return "", errors.New("it cannot be read")
	}
	defer f.Close()
	if i, err := f.Stat(); err != nil || !i.Mode().IsRegular() {
		return "", errors.New("it is not a plain file")
	}
	b, err := io.ReadAll(io.LimitReader(f, maxLabelFile+1))
	if err != nil {
		return "", errors.New("it cannot be read")
	}
	if len(b) > maxLabelFile {
		return "", errors.New("it is too big")
	}
	return label(string(b))
}

// settle fills what was not asked with the defaults of the hub. dir is the real path of the folder.
func (q *Request) settle(d hub.Defaults, dir string) {
	if q.CPUs == 0 {
		q.CPUs = cmp.Or(d.CPUs, 2)
	}
	if q.MemoryMB == 0 {
		q.MemoryMB = cmp.Or(d.MemoryMB, 4096)
	}
	if q.Minutes == 0 {
		q.Minutes = cmp.Or(d.Minutes, 120)
	}
	if q.Image == "" && !q.NoTools && q.Tools == "" && !q.toolsInPlace {
		q.Image = d.Image // it has its own tools: not when the project brings a list
	}
	if q.Image == hub.NoImage {
		q.Image = ""
	}
	if q.Retry = d.Retry; q.AskRetry != nil {
		q.Retry = *q.AskRetry
	}
	i, err := os.Lstat(filepath.Join(dir, ThirdPartyFile))
	q.Agreed = err == nil && i.Mode().IsRegular()
	if q.AskThird != nil {
		q.Agreed = *q.AskThird
	}
	q.ThirdParty = q.Agreed || d.ThirdParty && q.AskThird == nil
	if q.Private || private(dir) {
		q.ThirdParty, q.Agreed = false, false
	}
}

// ErrNobody means that the work should be done elsewhere.
var ErrNobody = errors.New("no machine can take this job")

// Submit packs the project and queues the job, or one job per part.
func Submit(s *hub.Store, q Request) (*Sent, error) {
	q.Label = ""
	if q.AskLabel != nil {
		v, err := label(*q.AskLabel)
		if err != nil {
			return nil, err
		}
		q.Label = v
	}
	d, err := hub.LoadDefaults()
	if err != nil {
		return nil, err
	}
	dir, err := filepath.Abs(q.Dir)
	if err == nil {
		dir, err = filepath.EvalSymlinks(dir)
	}
	if err != nil {
		return nil, err
	}
	home, _ := os.UserHomeDir()
	if h, err := filepath.EvalSymlinks(home); err == nil {
		home = h
	}
	if dir == "/" || dir == home || strings.HasPrefix(home, dir+"/") {
		return nil, errors.New("choose the folder of one project, not a whole account")
	}
	if _, err := os.Lstat(filepath.Join(dir, prep.File)); err == nil {
		q.toolsInPlace = true
	}
	q.settle(d, dir)
	noLabel := ""
	if q.AskLabel == nil {
		if q.Label, err = labelOf(dir); err != nil { // never a reason to stop a job
			noLabel = err.Error()
		}
	}
	j := q.Job
	j.Dir = dir
	if strings.TrimSpace(j.Command) == "" || len(j.Command) > 64<<10 {
		return nil, errors.New("a command is needed, of 64 KB at most")
	}
	for _, o := range j.Outputs {
		if err := pack.CheckResult(o); err != nil {
			return nil, err
		}
	}
	if j.CPUs < 0.1 || j.MemoryMB < 64 || j.Minutes < 1 || j.Minutes > proto.MaxMinutes {
		return nil, fmt.Errorf("limits out of range: at least 0.1 core and 64 MB, from 1 to %d minutes", proto.MaxMinutes)
	}
	if !q.NoTools && j.Tools == "" {
		b, err := os.ReadFile(filepath.Join(dir, prep.File))
		if err != nil && !errors.Is(err, os.ErrNotExist) {
			return nil, err
		}
		j.Tools = string(b)
	}
	r, err := prep.Parse(j.Tools)
	if err != nil {
		return nil, err
	}
	j.Tools = r.String()
	if err := possible(s, &j, q.Queue); err != nil {
		return nil, err
	}

	ignored, err := pack.Ignored(dir)
	if err != nil {
		return nil, err
	}
	skip := slices.Concat(pack.Never, ignored, q.Exclude)
	var items []string
	parts := max(q.Split, 1)
	if q.Each != "" {
		if q.Split > 1 {
			return nil, errors.New("choose either a number of parts or one part per file")
		}
		m, err := filepath.Glob(filepath.Join(dir, q.Each))
		if err != nil {
			return nil, err
		}
		for _, f := range m {
			if rel, err := filepath.Rel(dir, f); err == nil && filepath.IsLocal(rel) && !pack.Match(skip, rel) {
				items = append(items, filepath.ToSlash(rel))
			}
		}
		if parts = len(items); parts == 0 {
			return nil, fmt.Errorf("no file matches %q", q.Each)
		}
	}
	if parts > maxParts {
		return nil, fmt.Errorf("%d parts: the most is %d", parts, maxParts)
	}

	j.Status, j.Created = proto.Queued, time.Now()
	j.GiveUp = (q.Attached || q.GiveUp) && !q.Queue
	if q.Attached {
		j.PID, j.PIDStart = os.Getpid(), hub.ProcStart(os.Getpid())
	}
	sent := &Sent{NoLabel: noLabel, ID: cmp.Or(q.ID, hub.NewID())} // chosen before when someone has to follow it early
	if parts > 1 {
		j.Group, j.Parts = sent.ID, parts
	}
	var jobs []proto.Job
	undo := func(err error) (*Sent, error) {
		for _, x := range jobs {
			os.RemoveAll(s.Path(x.ID))
		}
		return nil, err
	}
	for i := range parts {
		x := j
		x.ID = sent.ID
		if parts > 1 {
			x.ID, x.Part = hub.NewID(), i+1
		}
		if items != nil {
			x.Item = items[i]
		}
		if err := os.Mkdir(s.Path(x.ID), 0o700); err != nil {
			return undo(err)
		}
		jobs = append(jobs, x)
		in := s.Path(x.ID, "input.tar")
		if i > 0 && items == nil { // same files for every part: keep them once
			if err := os.Link(s.Path(jobs[0].ID, "input.tar"), in); err != nil {
				return undo(err)
			}
			continue
		}
		n, left, inner, err := packTo(in, dir, skip, items, x.Item)
		if err != nil {
			return undo(err)
		}
		if inner && j.ThirdParty { // a private project somewhere inside this folder
			j.ThirdParty = false
			for k := range jobs {
				jobs[k].ThirdParty = false
			}
			if err := possible(s, &j, q.Queue); err != nil {
				return undo(err)
			}
		}
		sent.Bytes += n
		if i == 0 {
			sent.LeftOut = left
		}
	}
	err = s.Lock(func() error {
		for i := range jobs {
			if err := s.Save(&jobs[i]); err != nil {
				return err
			}
			sent.Jobs = append(sent.Jobs, jobs[i].ID)
		}
		return nil
	})
	if err != nil {
		return undo(err)
	}
	sent.Waking = s.WakeUp()
	return sent, nil
}

func packTo(file, dir string, skip, items []string, item string) (n int64, left []string, inner bool, err error) {
	f, err := os.OpenFile(file, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		return 0, nil, false, err
	}
	defer f.Close()
	w := &guarded{f: f, dir: filepath.Dir(file)}
	err = pack.Create(w, dir, []string{"."}, func(rel string) bool {
		if path.Base(rel) == PrivateFile {
			inner = true
		}
		if pack.Match(skip, rel) {
			left = append(left, rel)
			return true
		}
		return rel != item && slices.Contains(items, rel) // the files of the other parts
	})
	return w.n, left, inner, err
}

// guarded stops before the disk of the hub is full.
type guarded struct {
	f       *os.File
	dir     string
	n, next int64
}

func (g *guarded) Write(b []byte) (int, error) {
	if g.n >= g.next {
		var s syscall.Statfs_t
		if syscall.Statfs(g.dir, &s) == nil && int64(s.Bavail)*int64(s.Bsize) < 2<<30 {
			return 0, errors.New("less than 2 GB free on the hub: send a smaller folder")
		}
		g.next = g.n + 256<<20
	}
	n, err := g.f.Write(b)
	g.n += int64(n)
	return n, err
}

// Waiting explains why a job is still in the queue.
func Waiting(s *hub.Store, j *proto.Job) string {
	var why []string
	for _, m := range s.Machines() {
		switch {
		case j.Machine != "" && j.Machine != m.Name:
		case m.CanEver(j) != "" && !m.Seen.IsZero():
			why = append(why, m.Name+" "+m.CanEver(j))
		case m.JustLeft():
			why = append(why, m.Name+" has just stopped, and may come back")
		case !m.Alive():
			why = append(why, m.Name+" is "+m.Status())
		case m.Beat.Paused != "":
			why = append(why, m.Name+" is "+m.Beat.Paused)
		case time.Now().Before(j.Skip[m.Name]):
			why = append(why, m.Name+" did not take it, and will be asked again in a moment")
		case !m.Fresh():
			why = append(why, m.Name+" says nothing for now")
		case m.HasRoom(j, s.Jobs()):
			why = append(why, m.Name+" will be asked in a moment")
		default:
			why = append(why, m.Name+" is full")
		}
	}
	return strings.Join(why, ", ")
}

func possible(s *hub.Store, j *proto.Job, queue bool) error {
	ms := s.Machines()
	if j.Machine != "" && !slices.ContainsFunc(ms, func(m *hub.Machine) bool { return m.Name == j.Machine }) {
		return fmt.Errorf("unknown machine %q", j.Machine)
	}
	var why []string
	for _, m := range ms {
		if j.Machine != "" && m.Name != j.Machine {
			continue
		}
		switch r := m.CanEver(j); {
		case !m.Alive() && (m.Seen.IsZero() || r == ""):
			if queue || r == "" && (m.Wakeable() || m.JustLeft()) {
				return nil
			}
			why = append(why, m.Name+" is "+m.Status())
		case r != "":
			why = append(why, m.Name+" "+r)
		default:
			return nil
		}
	}
	if len(ms) == 0 {
		why = []string{"none was added yet"}
	}
	return fmt.Errorf("%w: %s", ErrNobody, strings.Join(why, ", "))
}

// Resolve finds one job, or every part of a group.
func Resolve(s *hub.Store, id string) ([]*proto.Job, error) {
	if !proto.JobRE.MatchString(id) {
		return nil, hub.ErrUnknown
	}
	if j, err := s.Get(id); err == nil {
		return []*proto.Job{j}, nil
	}
	var out []*proto.Job
	for _, j := range append(s.Jobs(), s.History(300)...) {
		if j.Group == id {
			out = append(out, j)
		}
	}
	if len(out) == 0 {
		return nil, hub.ErrUnknown
	}
	slices.SortFunc(out, func(a, b *proto.Job) int { return a.Part - b.Part })
	return out, nil
}

func Cancel(s *hub.Store, id string) error {
	return s.Lock(func() error {
		js, err := Resolve(s, id)
		if err != nil {
			return err
		}
		for _, j := range js {
			if j.Status != proto.Finished {
				j.Cancel = true
				if err := s.Save(j); err != nil {
					return err
				}
			}
		}
		s.Sweep()
		return nil
	})
}

// Fetch puts the results of a finished job in its project, then forgets its files.
// taken remembers what earlier parts brought, so that two parts never overwrite each other.
func Fetch(s *hub.Store, j *proto.Job, taken map[string]bool, say func(string)) error {
	if j.Status != proto.Finished {
		return errors.New("not finished yet")
	}
	if _, err := os.Stat(s.Path(j.ID)); err != nil {
		return errors.New("already fetched, or too old")
	}
	f, err := os.Open(s.Path(j.ID, "output.tar"))
	if err == nil {
		defer f.Close()
		skipped, err := pack.ExtractResults(f, j.Dir, j.Outputs, func(n string) (string, bool) {
			if taken[n] {
				e := path.Ext(n)
				n = fmt.Sprintf("%s.part-%d%s", strings.TrimSuffix(n, e), j.Part, e)
			}
			taken[n] = true
			say("received " + proto.Clean(n, 300))
			return n, true
		})
		if err != nil {
			return fmt.Errorf("unpacking the results: %w", err)
		}
		for _, n := range skipped {
			say("ignored " + proto.Clean(n, 300) + " (link, or not asked for)")
		}
	}
	return s.Lock(func() error { s.Archive(j); return nil })
}

// Wait follows jobs until they are all finished. onLog gets new output, onEnd each finished job.
func Wait(ctx context.Context, s *hub.Store, ids []string, onLog func(*proto.Job, []byte), onStart, onEnd func(*proto.Job)) error {
	type seen struct {
		pos     int64
		attempt int
		started bool
	}
	at := map[string]*seen{}
	left := slices.Clone(ids)
	for round := 0; ; round++ {
		if round%5 == 0 { // the hub has no service: whoever waits keeps the queue tidy
			s.Lock(func() error { s.Sweep(); return nil })
			s.WakeUp()
		}
		var still []string
		for _, id := range left {
			j, err := s.Get(id)
			if err != nil {
				return err
			}
			a := at[id]
			if a == nil {
				a = &seen{attempt: j.Attempt}
				at[id] = a
			}
			if j.Attempt != a.attempt {
				a.pos, a.started, a.attempt = 0, false, j.Attempt
			}
			if !a.started && (j.Status == proto.Running || j.Status == proto.Finished && hub.Ran(j)) {
				a.started = true
				onStart(j)
			}
			a.pos += follow(s.Path(id, "log"), a.pos, func(b []byte) { onLog(j, b) })
			if j.Status == proto.Finished {
				onEnd(j)
			} else {
				still = append(still, id)
			}
		}
		if left = still; len(left) == 0 {
			return nil
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(time.Second):
		}
	}
}

func follow(p string, pos int64, f func([]byte)) (n int64) {
	l, err := os.Open(p)
	if err != nil {
		return 0
	}
	defer l.Close()
	buf := make([]byte, 64<<10)
	for {
		k, err := l.ReadAt(buf, pos+n)
		if k > 0 {
			f(buf[:k])
			n += int64(k)
		}
		if err != nil {
			return n
		}
	}
}

// Log returns the end of a job's output.
func Log(s *hub.Store, id string, max int64) string {
	f, err := os.Open(s.Path(id, "log"))
	if err != nil {
		return ""
	}
	defer f.Close()
	if i, err := f.Stat(); err == nil && i.Size() > max {
		f.Seek(-max, io.SeekEnd)
	}
	b, _ := io.ReadAll(f)
	return strings.ToValidUTF8(string(b), "")
}
