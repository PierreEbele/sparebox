// Package worker runs on a machine that lends its power. It calls the hub; nothing ever calls it.
package worker

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"

	"github.com/PierreEbele/sparebox/internal/engine"
	"github.com/PierreEbele/sparebox/internal/proto"
)

type Config struct {
	Name       string            `json:"name"`
	Hub        string            `json:"hub"` // user@host
	Port       int               `json:"port"`
	Instance   string            `json:"instance"`
	Engine     string            `json:"engine"`
	Base       string            `json:"base"`
	CPUs       float64           `json:"cpus"`
	MemoryMB   int64             `json:"memory_mb"`
	DiskGB     int64             `json:"disk_gb"`     // most a job may write
	MinFreeGB  int64             `json:"min_free_gb"` // jobs stop below this
	MaxMinutes int               `json:"max_minutes"`
	BusyAt     int               `json:"busy_percent"` // no new job when the owner uses more than this
	GPU        bool              `json:"gpu"`
	Tools      bool              `json:"tools"`
	CacheGB    int64             `json:"cache_gb"`
	Images     map[string]string `json:"images"` // short name: local image
}

func Dir() string          { return filepath.Join(proto.Home(), "worker") }
func file(n string) string { return filepath.Join(Dir(), n) }
func Configured() bool     { _, err := os.Stat(file("config.json")); return err == nil }
func PubKey() (string, error) {
	b, err := os.ReadFile(file("key.pub"))
	return strings.TrimSpace(string(b)), err
}

func Load() (*Config, error) {
	b, err := os.ReadFile(file("config.json"))
	if errors.Is(err, os.ErrNotExist) {
		return nil, errors.New("this machine lends nothing yet: run \"sparebox worker setup\"")
	}
	if err != nil {
		return nil, err
	}
	c := new(Config)
	if err := json.Unmarshal(b, c); err != nil {
		return nil, fmt.Errorf("config.json: %w", err)
	}
	return c, c.check()
}

func (c *Config) Save() error {
	if err := c.check(); err != nil {
		return err
	}
	b, _ := json.MarshalIndent(c, "", "  ")
	return proto.WriteFile(file("config.json"), append(b, '\n'), 0o600)
}

func (c *Config) check() error {
	u, h, ok := strings.Cut(c.Hub, "@")
	switch {
	case !proto.NameRE.MatchString(c.Name):
		return errors.New("name: use lowercase letters, digits and dashes")
	case !ok || u == "" || h == "" || strings.HasPrefix(u, "-") || strings.ContainsAny(c.Hub, " \t\n\"'"):
		return errors.New("hub: expected user@host")
	case c.Port < 1 || c.Port > 65535:
		return errors.New("port: out of range")
	case c.CPUs < 0.1 || c.CPUs > float64(runtime.NumCPU()):
		return fmt.Errorf("cpus: between 0.1 and %d on this machine", runtime.NumCPU())
	case c.MemoryMB < 128 || c.MemoryMB > TotalMB():
		return fmt.Errorf("memory: between 128 and %d MB on this machine", TotalMB())
	case c.DiskGB < 1 || c.MinFreeGB < 1 || c.CacheGB < 0:
		return errors.New("disk, min-free: at least 1 GB")
	case c.MaxMinutes < 1 || c.MaxMinutes > proto.MaxMinutes:
		return fmt.Errorf("max-minutes: between 1 and %d", proto.MaxMinutes)
	case c.BusyAt < 1 || c.BusyAt > 100:
		return errors.New("busy: between 1 and 100")
	case len(c.Instance) < 8:
		return errors.New("instance is missing")
	}
	for n, r := range c.Images {
		if !proto.ImageRE.MatchString(n) || r == "" || strings.HasPrefix(r, "-") {
			return fmt.Errorf("image %q: bad name", n)
		}
	}
	return nil
}

// Defaults lend half of the cores and a third of the memory. The disk is the one of this account.
func Defaults() Config {
	home, _ := os.UserHomeDir()
	c := Config{Port: 22, Base: "docker.io/library/debian:trixie-slim", CPUs: max(float64(runtime.NumCPU())/2, 0.5),
		MemoryMB: max(TotalMB()/3, 256), MaxMinutes: proto.MaxMinutes, BusyAt: 70, Tools: true,
		Images: map[string]string{}}
	c.fitDisk(diskGB(home))
	return c
}

// fitDisk chooses limits that leave room for the owner, and still let a small disk be useful.
func (c *Config) fitDisk(total float64) {
	part := func(share, most float64) int64 { return int64(min(max(math.Round(total*share), 1), most)) }
	c.MinFreeGB, c.DiskGB, c.CacheGB = part(0.15, 20), part(0.4, 40), part(0.2, 20)
}

// FitDisk does it for the disk where the engine keeps its data, which may be another one.
func (c *Config) FitDisk(ctx context.Context) {
	if c.Engine == "" {
		c.Engine = engine.Detect()
	}
	if r, err := engine.Root(ctx, c.Engine); err == nil && diskGB(r) > 0 {
		c.fitDisk(diskGB(r))
	}
}

const diskFull = "disk almost full"

// room tells why no job can be taken for lack of disk: in a few words, then with what to do.
func (c *Config) room(total, free float64) (short, long string) {
	need := float64(c.MinFreeGB) + 1
	switch {
	case total < need:
		fit := *c
		fit.fitDisk(total)
		return proto.DiskTooSmall, fmt.Sprintf("this disk holds %.0f GB in all, and a job needs %.0f GB free (min-free=%dg, plus 1). It will never take a job. Try: sparebox worker set min-free=%dg disk=%dg cache=%dg",
			total, need, c.MinFreeGB, fit.MinFreeGB, fit.DiskGB, fit.CacheGB)
	case free < need:
		return diskFull, fmt.Sprintf("%.1f GB free, and a job needs %.0f GB (min-free=%dg, plus 1). It takes no job until there is more room, or a lower min-free", free, need, c.MinFreeGB)
	}
	return "", ""
}

func meminfo(key string) int64 {
	b, _ := os.ReadFile("/proc/meminfo")
	for _, l := range strings.Split(string(b), "\n") {
		if v, ok := strings.CutPrefix(l, key+":"); ok {
			n, _ := strconv.ParseInt(strings.Fields(v)[0], 10, 64)
			return n >> 10
		}
	}
	return 0
}

func TotalMB() int64 { return meminfo("MemTotal") }

func diskGB(p string) float64 {
	var s syscall.Statfs_t
	if syscall.Statfs(p, &s) != nil {
		return 0
	}
	return float64(s.Blocks) * float64(s.Bsize) / (1 << 30)
}

func freeGB(p string) float64 {
	var s syscall.Statfs_t
	if syscall.Statfs(p, &s) != nil {
		return 0
	}
	return float64(s.Bavail) * float64(s.Bsize) / (1 << 30)
}

// Flags are empty files, so that a simple command can change the behaviour of the service.
func SetFlag(n string, on bool) error {
	if !on {
		err := os.Remove(file(n))
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		return err
	}
	return os.WriteFile(file(n), nil, 0o600)
}
func Flag(n string) bool { _, err := os.Stat(file(n)); return err == nil }

// Status is what the service tells the status command and the tray icon.
type Status struct {
	PID       int       `json:"pid"`
	Connected bool      `json:"connected"`
	Paused    string    `json:"paused"`
	Problem   string    `json:"problem,omitempty"` // why it can take no job, with what to do
	Jobs      []Current `json:"jobs"`
}
type Current struct {
	ID      string `json:"id"`
	Command string `json:"command"`
	Phase   string `json:"phase"`
	Since   int64  `json:"since"`
	GPU     bool   `json:"gpu"`

	Ref      string  `json:"ref"`
	Cgroup   string  `json:"cgroup"`
	CPUs     float64 `json:"cpus"`
	MemoryMB int64   `json:"memory_mb"`
}

// ReadStatus returns nil when the service is not running.
func ReadStatus() *Status {
	b, err := os.ReadFile(file("status.json"))
	s := new(Status)
	if err != nil || json.Unmarshal(b, s) != nil || syscall.Kill(s.PID, 0) != nil {
		return nil
	}
	return s
}

// Past is a finished job, kept on this machine for its owner.
type Past struct {
	ID      string `json:"id"`
	Command string `json:"command"`
	Start   int64  `json:"start"`
	End     int64  `json:"end"`
	Code    int    `json:"code"`
	Reason  string `json:"reason"`
}

var pastMu sync.Mutex

// History lists the last jobs, newest first.
func History() []Past {
	h := []Past{}
	b, _ := os.ReadFile(file("history.json"))
	json.Unmarshal(b, &h)
	return h
}

func remember(p Past) {
	pastMu.Lock()
	defer pastMu.Unlock()
	h := append([]Past{p}, History()...)
	b, _ := json.Marshal(h[:min(len(h), 30)])
	proto.WriteFile(file("history.json"), b, 0o600)
}

func stopFile(ref string) string { return filepath.Join(file("stop"), ref) }

// Stop asks the service to stop one job. The other ones go on.
func Stop(ref string) error {
	s := ReadStatus()
	if s == nil || !slices.ContainsFunc(s.Jobs, func(j Current) bool { return j.Ref == ref }) {
		return errors.New("this job is already finished")
	}
	if err := os.MkdirAll(file("stop"), 0o700); err != nil {
		return err
	}
	return os.WriteFile(stopFile(ref), nil, 0o600)
}

// Usage reads what a running job uses: seconds of processor so far, and memory in MB.
func (c Current) Usage() (cpu float64, mb int64) {
	if c.Cgroup == "" {
		return 0, 0
	}
	b, _ := os.ReadFile(filepath.Join(c.Cgroup, "memory.current"))
	n, _ := strconv.ParseInt(strings.TrimSpace(string(b)), 10, 64)
	b, _ = os.ReadFile(filepath.Join(c.Cgroup, "memory.stat"))
	for _, l := range strings.Split(string(b), "\n") {
		if v, ok := strings.CutPrefix(l, "inactive_file "); ok { // files the kernel can forget
			i, _ := strconv.ParseInt(v, 10, 64)
			n -= i
		}
	}
	return boxSeconds(c.Cgroup), max(n, 0) >> 20
}

// TrayLock is held by the icon while it is shown.
func TrayLock() string { return file("tray.lock") }
