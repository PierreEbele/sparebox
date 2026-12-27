package hub

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/PierreEbele/sparebox/internal/proto"
)

// Machine is a computer allowed to take jobs. Name comes from its SSH key, never from what it says.
type Machine struct {
	Name string     `json:"-"`
	Rank int        `json:"rank"`
	Seen time.Time  `json:"-"`
	Left bool       `json:"-"` // it said goodbye, and was not heard since
	Off  bool       `json:"-"` // because its owner turned it off
	Beat proto.Beat `json:"-"`

	ThirdParty bool  `json:"third_party,omitempty"` // it gets only the jobs that allow it
	Ask        bool  `json:"ask,omitempty"`         // and the defaults of the hub are not enough
	Wake       *Wake `json:"wake,omitempty"`
	waking     waking
}

func (m *Machine) Alive() bool { return !m.Left && time.Since(m.Seen) < aliveFor }

// JustLeft tells that its service stopped a moment ago, but not because the owner turned it off: it is
// often restarting.
func (m *Machine) JustLeft() bool { return m.Left && !m.Off && time.Since(m.Seen) < giveUp }

func (s *Store) mpath(name, f string) string { return filepath.Join(s.Dir, "machines", name, f) }

func (s *Store) Machine(name string) (*Machine, error) {
	if !proto.NameRE.MatchString(name) {
		return nil, errors.New("bad machine name")
	}
	b, err := os.ReadFile(s.mpath(name, "machine.json"))
	if err != nil {
		return nil, fmt.Errorf("unknown machine %q", name)
	}
	m := &Machine{Name: name}
	if err := json.Unmarshal(b, m); err != nil {
		return nil, err
	}
	if b, err := os.ReadFile(s.mpath(name, "beat.json")); err == nil && json.Unmarshal(b, &m.Beat) == nil {
		if i, err := os.Stat(s.mpath(name, "beat.json")); err == nil {
			m.Seen = i.ModTime()
		}
		if i, err := os.Stat(s.mpath(name, "bye")); err == nil {
			m.Left = i.ModTime().After(m.Seen)
			why, _ := os.ReadFile(s.mpath(name, "bye"))
			m.Off = m.Left && string(why) != "rest"
		}
	}
	if b, err := os.ReadFile(s.mpath(name, "waking.json")); err == nil && json.Unmarshal(b, &m.waking) == nil && m.Seen.After(m.waking.Failed) && !m.waking.Failed.IsZero() {
		m.waking = waking{Until: m.waking.Until} // it came back since
	}
	return m, nil
}

// Machines are sorted by preference.
func (s *Store) Machines() []*Machine {
	var out []*Machine
	es, _ := os.ReadDir(filepath.Join(s.Dir, "machines"))
	for _, e := range es {
		if m, err := s.Machine(e.Name()); err == nil {
			out = append(out, m)
		}
	}
	sort.SliceStable(out, func(a, b int) bool { return out[a].Rank < out[b].Rank })
	return out
}

func (s *Store) saveMachine(m *Machine) error {
	b, _ := json.Marshal(m)
	return proto.WriteFile(s.mpath(m.Name, "machine.json"), b, 0o600)
}

func authorizedKeys() (string, error) {
	if p := os.Getenv("SPAREBOX_AUTHORIZED_KEYS"); p != "" {
		return p, nil
	}
	h, err := os.UserHomeDir()
	return filepath.Join(h, ".ssh", "authorized_keys"), err
}

func editKeys(name, line string) error {
	p, err := authorizedKeys()
	if err != nil {
		return err
	}
	if r, err := filepath.EvalSymlinks(p); err == nil {
		p = r
	}
	b, err := os.ReadFile(p)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	var keep []string
	for _, l := range strings.Split(strings.TrimRight(string(b), "\n"), "\n") {
		if l != "" && !strings.HasSuffix(l, " sparebox:"+name) || l == "" && len(keep) > 0 {
			keep = append(keep, l)
		}
	}
	if line != "" {
		keep = append(keep, line)
	}
	if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
		return err
	}
	out := strings.Join(keep, "\n")
	if out != "" {
		out += "\n"
	}
	return proto.WriteFile(p, []byte(out), 0o600)
}

// AddMachine lets the holder of key run the gate, and nothing else.
func (s *Store) AddMachine(name, key string) error {
	if !proto.NameRE.MatchString(name) {
		return errors.New("a machine name is made of lowercase letters, digits and dashes")
	}
	f := strings.Fields(key)
	if len(f) < 2 || f[0] != "ssh-ed25519" || len(f[1]) != 68 || !strings.HasPrefix(f[1], "AAAAC3NzaC1lZDI1NTE5") || strings.ContainsAny(f[1], "\"\\,") {
		return errors.New("expected an ssh-ed25519 public key, as printed by \"sparebox worker setup\"")
	}
	exe, err := os.Executable()
	if err != nil {
		return err
	}
	home := proto.Home()
	if strings.ContainsAny(exe+home, "\"'\\\n ") {
		return errors.New("the path of sparebox contains a space or a quote: move it first")
	}
	return s.Lock(func() error {
		if _, err := s.Machine(name); err == nil {
			return fmt.Errorf("%s already exists: remove it first", name)
		}
		if p, err := authorizedKeys(); err == nil {
			if b, _ := os.ReadFile(p); strings.Contains(string(b), f[1]) {
				return errors.New("this key is already in authorized_keys")
			}
		}
		if err := os.MkdirAll(filepath.Join(s.Dir, "machines", name), 0o700); err != nil {
			return err
		}
		if err := s.saveMachine(&Machine{Name: name, Rank: len(s.Machines()) + 1}); err != nil {
			return err
		}
		cmd := exe + " gate " + name
		if os.Getenv("SPAREBOX_HOME") != "" {
			cmd = "SPAREBOX_HOME=" + home + " " + cmd
		}
		return editKeys(name, fmt.Sprintf("restrict,command=\"%s\" %s %s sparebox:%s", cmd, f[0], f[1], name))
	})
}

// RemoveMachine revokes the key first. Gates already open notice within a second.
func (s *Store) RemoveMachine(name string) error {
	if !proto.NameRE.MatchString(name) {
		return errors.New("bad machine name")
	}
	return s.Lock(func() error {
		if err := editKeys(name, ""); err != nil {
			return err
		}
		if _, err := s.Machine(name); err != nil {
			return err
		}
		if err := os.RemoveAll(filepath.Join(s.Dir, "machines", name)); err != nil {
			return err
		}
		s.Sweep()
		return nil
	})
}

// Order sets the order of preference. Machines left out go last.
func (s *Store) Order(names []string) error {
	return s.Lock(func() error {
		for _, n := range names {
			if _, err := s.Machine(n); err != nil {
				return err
			}
		}
		pos := func(n string) int {
			for i, x := range names {
				if x == n {
					return i
				}
			}
			return len(names)
		}
		ms := s.Machines()
		sort.SliceStable(ms, func(a, b int) bool { return pos(ms[a].Name) < pos(ms[b].Name) })
		for i, m := range ms {
			m.Rank = i + 1
			if err := s.saveMachine(m); err != nil {
				return err
			}
		}
		return nil
	})
}

// CanEver tells why a machine could never run a job, or "" if it could.
func (m *Machine) CanEver(j *proto.Job) string {
	b := m.Beat
	switch {
	case j.Machine != "" && j.Machine != m.Name:
		return "another machine was asked for"
	case m.ThirdParty && !j.ThirdParty:
		return "belongs to a third party, which this job does not allow"
	case m.Ask && !j.Agreed:
		return "belongs to a third party, and has to be allowed for each project"
	case b.Paused == proto.DiskTooSmall:
		return "has a disk too small for its settings"
	case b.Paused == proto.NoBox:
		return "cannot start a box: its owner can run \"sparebox worker check\" there"
	case j.CPUs > b.CPUs:
		return fmt.Sprintf("lends %g cores", b.CPUs)
	case j.MemoryMB > b.MemoryMB:
		return fmt.Sprintf("lends %d MB of memory", b.MemoryMB)
	case j.GPU && !b.GPU:
		return "does not lend a graphics card"
	case j.Minutes > b.MaxMinutes:
		return fmt.Sprintf("lends %d minutes at most", b.MaxMinutes)
	case j.Tools != "" && !b.Tools:
		return "does not install tools"
	}
	if j.Image != "" {
		for _, i := range b.Images {
			if i == j.Image {
				return ""
			}
		}
		return "does not have image " + j.Image
	}
	return ""
}

// HasRoom tells whether a job fits beside the ones that m has already.
func (m *Machine) HasRoom(j *proto.Job, jobs []*proto.Job) bool {
	cpus, mem := m.Beat.CPUs, m.Beat.MemoryMB
	free := m.Beat.FreeMB
	if !m.Alive() { // what it said before it fell asleep
		free = mem
	}
	for _, o := range jobs {
		if o.RunsOn != m.Name || o.Status != proto.Running && o.Status != proto.Offered {
			continue
		}
		if j.GPU && o.GPU {
			return false
		}
		cpus -= o.CPUs
		mem -= o.MemoryMB
		if time.Since(o.Started) < 30*time.Second { // not visible yet in the free memory
			free -= o.MemoryMB
		}
	}
	return j.CPUs <= cpus+1e-6 && j.MemoryMB <= mem && j.MemoryMB <= free
}

// Fresh tells whether it was heard from just now, so that an offer would reach it.
func (m *Machine) Fresh() bool { return m.Alive() && time.Since(m.Seen) < freshFor }

func (m *Machine) ready() bool { return m.Fresh() && m.Beat.Paused == "" }

// Next picks the job that machine name should take now, if any. Call it with the lock held.
func (s *Store) Next(name string) *proto.Job {
	jobs, machines := s.Jobs(), s.Machines()
	held := map[string]bool{} // machines kept free for a big job that has waited long enough
	now := time.Now()
	for _, j := range jobs {
		if j.Status != proto.Queued || j.Cancel {
			continue
		}
		for _, m := range machines { // best machine first
			if held[m.Name] || !m.ready() || now.Before(j.Skip[m.Name]) || m.CanEver(j) != "" {
				continue
			}
			if !m.HasRoom(j, jobs) {
				if now.Sub(j.Created) > holdAfter {
					held[m.Name] = true
				}
				continue
			}
			if m.Name == name {
				return j
			}
			// A better machine has room: count the job as its own, and look at the next one.
			j.Status, j.RunsOn, j.Started = proto.Offered, m.Name, now
			break
		}
	}
	return nil
}
