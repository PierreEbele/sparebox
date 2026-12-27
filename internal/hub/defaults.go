package hub

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/PierreEbele/sparebox/internal/proto"
)

// Defaults are what the owner of the hub chose for the jobs that do not say otherwise.
type Defaults struct {
	Image      string  `json:"image,omitempty"`
	CPUs       float64 `json:"cpus,omitempty"`
	MemoryMB   int64   `json:"memory_mb,omitempty"`
	Minutes    int     `json:"minutes,omitempty"`
	ThirdParty bool    `json:"third_party,omitempty"`
	Retry      bool    `json:"retry,omitempty"`
}

// NoImage is written where an image is expected, to start from the plain system.
const NoImage = "none"

func defaultsPath() string { return filepath.Join(proto.Home(), "hub", "defaults.json") }

// LoadDefaults returns empty settings when none were chosen. Settings that cannot be read are an error:
// guessing could send a project where its owner does not want it.
func LoadDefaults() (Defaults, error) {
	var d Defaults
	b, err := os.ReadFile(defaultsPath())
	if errors.Is(err, os.ErrNotExist) {
		return d, nil
	}
	if err == nil {
		if err = json.Unmarshal(b, &d); err == nil {
			err = d.check()
		}
	}
	if err != nil {
		return Defaults{}, fmt.Errorf("the default settings cannot be used (%s): %w", defaultsPath(), err)
	}
	return d, nil
}

func (d Defaults) Save() error {
	if err := d.check(); err != nil {
		return err
	}
	if d == (Defaults{}) {
		if err := os.Remove(defaultsPath()); !errors.Is(err, os.ErrNotExist) {
			return err
		}
		return nil
	}
	b, _ := json.MarshalIndent(d, "", "  ")
	return proto.WriteFile(defaultsPath(), append(b, '\n'), 0o600)
}

func (d Defaults) check() error {
	switch {
	case d.Image != "" && (!proto.ImageRE.MatchString(d.Image) || d.Image == NoImage):
		return fmt.Errorf("image: %q is not the name of an image that a machine can lend", d.Image)
	case d.CPUs != 0 && !(d.CPUs >= 0.1 && d.CPUs <= 1024):
		return errors.New("cpus: at least 0.1")
	case d.MemoryMB != 0 && (d.MemoryMB < 64 || d.MemoryMB > 1<<30):
		return errors.New("memory: at least 64m")
	case d.Minutes != 0 && (d.Minutes < 1 || d.Minutes > proto.MaxMinutes):
		return fmt.Errorf("minutes: from 1 to %d", proto.MaxMinutes)
	}
	return nil
}

// Set changes one setting, written name=value. An empty value removes it.
func (d *Defaults) Set(kv string) error {
	k, v, ok := strings.Cut(kv, "=")
	if !ok {
		return fmt.Errorf("%q: write name=value, or name= to remove it", kv)
	}
	var err error
	yes := func(p *bool) {
		if *p = v == "on"; v != "on" && v != "off" && v != "" {
			err = errors.New("on or off")
		}
	}
	switch k {
	case "image":
		d.Image = v
	case "cpus":
		if d.CPUs = 0; v != "" {
			if d.CPUs, err = strconv.ParseFloat(v, 64); err != nil || !(d.CPUs >= 0.1) {
				err = fmt.Errorf("%q is not a number of cores, such as 2 or 0.5", v)
			}
		}
	case "memory":
		if d.MemoryMB = 0; v != "" {
			d.MemoryMB, err = proto.Size(v)
		}
	case "minutes":
		if d.Minutes = 0; v != "" {
			if d.Minutes, err = strconv.Atoi(v); err != nil || d.Minutes < 1 {
				err = fmt.Errorf("%q is not a number of minutes", v)
			}
		}
	case "third-party":
		yes(&d.ThirdParty)
	case "retry":
		yes(&d.Retry)
	default:
		return fmt.Errorf("unknown setting %q: choose among image, cpus, memory, minutes, third-party and retry", k)
	}
	if err != nil {
		return fmt.Errorf("%s: %w", k, err)
	}
	return d.check()
}

// Lines show the settings the way they are written.
func (d Defaults) Lines() (out []string) {
	add := func(on bool, f string, a ...any) {
		if on {
			out = append(out, fmt.Sprintf(f, a...))
		}
	}
	add(d.Image != "", "image=%s", d.Image)
	add(d.CPUs != 0, "cpus=%g", d.CPUs)
	add(d.MemoryMB != 0, "memory=%s", Memory(d.MemoryMB))
	add(d.Minutes != 0, "minutes=%d", d.Minutes)
	add(d.ThirdParty, "third-party=on")
	add(d.Retry, "retry=on")
	return out
}

// Memory writes a size the way it is given.
func Memory(mb int64) string {
	if mb%1024 == 0 {
		return fmt.Sprintf("%dg", mb>>10)
	}
	return fmt.Sprintf("%dm", mb)
}
