// Package hub is the queue. It is a plain directory guarded by a file lock: no service runs on the hub.
package hub

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/PierreEbele/sparebox/internal/proto"
)

const (
	aliveFor   = 35 * time.Second // a machine is usable if it was heard from this recently
	freshFor   = 12 * time.Second // it gets an offer only if it was heard from this recently: it may be frozen
	lostAfter  = 90 * time.Second // its jobs are given up after this long
	offerFor   = 30 * time.Second // time to confirm an offer
	giveUp     = 30 * time.Second // machines all off for this long: stop waiting for them
	skipFor    = 2 * time.Minute  // a machine that did not confirm is skipped for this long
	holdAfter  = 10 * time.Minute // after this wait, smaller jobs may no longer overtake
	keepResult = 7 * 24 * time.Hour
)

type Store struct {
	Dir   string
	spawn func(name string) error // starts a waker
}

func Open() (*Store, error) {
	s := &Store{Dir: filepath.Join(proto.Home(), "hub"), spawn: spawnWaker}
	for _, d := range []string{"jobs", "history", "machines"} {
		if err := os.MkdirAll(filepath.Join(s.Dir, d), 0o700); err != nil {
			return nil, err
		}
	}
	return s, nil
}

// Exists tells whether this account has been used as a hub.
func Exists() bool {
	_, err := os.Stat(filepath.Join(proto.Home(), "hub"))
	return err == nil
}

func (s *Store) Path(id string, f ...string) string {
	return filepath.Join(append([]string{s.Dir, "jobs", id}, f...)...)
}

// Lock runs f alone among all sparebox processes of this hub.
func (s *Store) Lock(f func() error) error {
	l, err := os.OpenFile(filepath.Join(s.Dir, "lock"), os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return err
	}
	defer l.Close()
	for {
		err = syscall.Flock(int(l.Fd()), syscall.LOCK_EX)
		if err != syscall.EINTR {
			break
		}
	}
	if err != nil {
		return err
	}
	return f()
}

func NewID() string {
	b := make([]byte, 4)
	rand.Read(b)
	return time.Now().UTC().Format("20060102-150405") + "-" + hex.EncodeToString(b)
}

func (s *Store) Save(j *proto.Job) error {
	b, err := json.Marshal(j)
	if err != nil {
		return err
	}
	return proto.WriteFile(s.Path(j.ID, "job.json"), b, 0o600)
}

func readJob(p string) (*proto.Job, error) {
	b, err := os.ReadFile(p)
	if err != nil {
		return nil, err
	}
	j := new(proto.Job)
	return j, json.Unmarshal(b, j)
}

var ErrUnknown = errors.New("unknown job")

func (s *Store) Get(id string) (*proto.Job, error) {
	if !proto.JobRE.MatchString(id) {
		return nil, ErrUnknown
	}
	j, err := readJob(s.Path(id, "job.json"))
	if errors.Is(err, os.ErrNotExist) {
		j, err = readJob(filepath.Join(s.Dir, "history", id+".json"))
	}
	if errors.Is(err, os.ErrNotExist) {
		return nil, ErrUnknown
	}
	return j, err
}

// Jobs lists live jobs in the order they should be served.
func (s *Store) Jobs() []*proto.Job {
	var out []*proto.Job
	es, _ := os.ReadDir(filepath.Join(s.Dir, "jobs"))
	for _, e := range es {
		if j, err := readJob(s.Path(e.Name(), "job.json")); err == nil {
			out = append(out, j)
		}
	}
	sort.SliceStable(out, func(a, b int) bool {
		if out[a].Urgent != out[b].Urgent {
			return out[a].Urgent
		}
		if !out[a].Created.Equal(out[b].Created) {
			return out[a].Created.Before(out[b].Created)
		}
		return out[a].Part < out[b].Part
	})
	return out
}

func (s *Store) History(n int) []*proto.Job {
	es, _ := os.ReadDir(filepath.Join(s.Dir, "history"))
	var out []*proto.Job
	for i := len(es) - 1; i >= 0 && len(out) < n; i-- {
		if j, err := readJob(filepath.Join(s.Dir, "history", es[i].Name())); err == nil {
			out = append(out, j)
		}
	}
	return out
}

// Archive keeps the summary of a job and deletes its files.
func (s *Store) Archive(j *proto.Job) {
	if b, err := json.Marshal(j); err == nil {
		proto.WriteFile(filepath.Join(s.Dir, "history", j.ID+".json"), b, 0o600)
	}
	os.RemoveAll(s.Path(j.ID))
}

// ProcStart identifies a process beyond its number, which the system reuses.
func ProcStart(pid int) string {
	b, err := os.ReadFile(fmt.Sprintf("/proc/%d/stat", pid))
	if err != nil {
		return ""
	}
	f := strings.Fields(string(b[strings.LastIndexByte(string(b), ')')+1:]))
	if len(f) < 20 {
		return ""
	}
	return f[19]
}

func orphan(j *proto.Job) bool { return j.PID != 0 && ProcStart(j.PID) != j.PIDStart }

func end(j *proto.Job, code int, reason string) {
	j.Status, j.Code, j.Reason, j.Ended = proto.Finished, code, reason, time.Now()
}

// lose closes a running job that its machine will not finish, or puts it back in the queue.
func (s *Store) lose(j *proto.Job, why string) {
	again := !j.Cancel && j.Retry && j.Attempt < 2
	if j.Cancel {
		end(j, proto.CodeCancelled, "cancelled")
	} else {
		end(j, proto.CodeUnavailable, why)
	}
	s.record(j)
	if again {
		j.Status, j.RunsOn, j.Code, j.Reason, j.Requeued, j.Ended = proto.Queued, "", 0, "", j.Ended, time.Time{}
		os.Remove(s.Path(j.ID, "log"))
	}
}

// deserted tells why nobody will run a job: every machine that could has been off for a while, or did
// not wake up. It returns "" as long as there is hope.
func (s *Store) deserted(j *proto.Job) string {
	why := "every machine that could run this is off"
	for _, m := range s.Machines() {
		if m.CanEver(j) != "" {
			continue
		}
		if m.Alive() || m.Wakeable() || !m.Asleep() && time.Since(m.Seen) < giveUp {
			return ""
		}
		if m.Asleep() {
			why = m.Name + " did not wake up: " + m.waking.Why
		}
	}
	return why
}

// Sweep brings every job up to date. Call it with the lock held.
func (s *Store) Sweep() {
	now := time.Now()
	for _, j := range s.Jobs() {
		before := *j
		if orphan(j) && j.Status != proto.Finished {
			j.Cancel = true
		}
		switch j.Status {
		case proto.Queued:
			if j.Cancel {
				end(j, proto.CodeCancelled, "cancelled")
			} else if j.GiveUp {
				if why := s.deserted(j); why != "" {
					end(j, proto.CodeUnavailable, why)
				}
			}
		case proto.Offered:
			if j.Cancel {
				end(j, proto.CodeCancelled, "cancelled")
			} else if now.Sub(j.Offered) > offerFor {
				// A machine that said nothing since then is asleep. It did not refuse the job.
				if m, _ := s.Machine(j.RunsOn); m != nil && m.Seen.After(j.Offered) {
					if j.Skip == nil {
						j.Skip = map[string]time.Time{}
					}
					j.Skip[j.RunsOn] = now.Add(skipFor)
				}
				j.Status, j.RunsOn = proto.Queued, ""
			}
		case proto.Running:
			if m, _ := s.Machine(j.RunsOn); m == nil || now.Sub(m.Seen) > lostAfter {
				s.lose(j, "the machine stopped answering")
			}
		}
		if j.Status == proto.Finished && (orphan(j) || now.Sub(j.Ended) > keepResult) {
			s.Archive(j)
			continue
		}
		if before.Status != j.Status || before.Cancel != j.Cancel {
			s.Save(j)
		}
	}
	// Folders left by a submission that died before the job was written.
	es, _ := os.ReadDir(filepath.Join(s.Dir, "jobs"))
	for _, e := range es {
		if _, err := os.Stat(s.Path(e.Name(), "job.json")); err != nil {
			if i, err := e.Info(); err == nil && now.Sub(i.ModTime()) > 24*time.Hour {
				os.RemoveAll(s.Path(e.Name()))
			}
		}
	}
	if es, _ := os.ReadDir(filepath.Join(s.Dir, "history")); len(es) > 300 {
		for _, e := range es[:len(es)-300] {
			os.Remove(filepath.Join(s.Dir, "history", e.Name()))
		}
	}
}

// ParseID splits "job.attempt": a late answer from an earlier attempt must not count.
func ParseID(s string) (string, int, bool) {
	id, a, ok := strings.Cut(s, ".")
	n, err := strconv.Atoi(a)
	return id, n, ok && err == nil && proto.JobRE.MatchString(id)
}
