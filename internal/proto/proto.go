// Package proto holds the types shared by the hub and the machines.
package proto

import (
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"
)

// Exit codes with a meaning of their own.
const (
	CodeUnavailable = 75  // no machine could run or finish the job: do it elsewhere
	CodeDisk        = 122 // too much disk used
	CodeTimeout     = 124 // time limit reached
	CodeCancelled   = 130 // cancelled
)

const (
	MaxLog     = 20 << 20
	MaxMinutes = 720
)

const (
	Queued   = "queued"
	Offered  = "offered"
	Running  = "running"
	Finished = "finished"
)

// PausedByOwner is what a machine says when its owner put it on pause.
const PausedByOwner = "paused by its owner"

// DiskTooSmall is what it says when no job will ever find enough room.
const DiskTooSmall = "disk too small for its settings"

// NoBox is what it says when it tried to start a box and could not.
const NoBox = "cannot start a box"

// Job is what the hub stores and what a machine receives.
type Job struct {
	ID       string   `json:"id"`
	Command  string   `json:"command"`
	Outputs  []string `json:"outputs,omitempty"`
	CPUs     float64  `json:"cpus"`
	MemoryMB int64    `json:"memory_mb"`
	GPU      bool     `json:"gpu,omitempty"`
	Minutes  int      `json:"minutes"`
	Image    string   `json:"image,omitempty"`
	Tools    string   `json:"tools,omitempty"`
	Machine  string   `json:"machine,omitempty"`
	Urgent   bool     `json:"urgent,omitempty"`
	Retry    bool     `json:"retry,omitempty"`
	Group    string   `json:"group,omitempty"`
	Part     int      `json:"part,omitempty"`
	Parts    int      `json:"parts,omitempty"`
	Item     string   `json:"item,omitempty"`

	Dir        string               `json:"dir,omitempty"`
	Label      string               `json:"label,omitempty"`       // what the job is for, in one word. Only for the figures of the hub
	ThirdParty bool                 `json:"third_party,omitempty"` // may run on a machine that belongs to someone else
	Agreed     bool                 `json:"agreed,omitempty"`      // the project or the command said so, not only the defaults
	GiveUp     bool                 `json:"give_up,omitempty"`     // do not wait for machines that are all off
	PID        int                  `json:"pid,omitempty"`
	PIDStart   string               `json:"pid_start,omitempty"`
	Status     string               `json:"status"`
	RunsOn     string               `json:"runs_on,omitempty"`
	Attempt    int                  `json:"attempt"`
	Code       int                  `json:"code"`
	Reason     string               `json:"reason,omitempty"`
	Cancel     bool                 `json:"cancel,omitempty"`
	Skip       map[string]time.Time `json:"skip,omitempty"`
	Created    time.Time            `json:"created"`
	Offered    time.Time            `json:"offered,omitzero"`
	Started    time.Time            `json:"started,omitzero"`
	Ended      time.Time            `json:"ended,omitzero"`
	Requeued   time.Time            `json:"requeued,omitzero"` // back in the queue after a machine was lost

	// Measures of the current attempt. Absent when nobody took them.
	Sent       *int64   `json:"sent_bytes,omitempty"`
	Received   *int64   `json:"received_bytes,omitempty"`
	CPUSeconds *float64 `json:"cpu_seconds,omitempty"`
	PeakMB     *int64   `json:"memory_peak_mb,omitempty"`
	Woken      *bool    `json:"woken,omitempty"` // the machine was woken up for it
}

// ForMachine drops everything a machine has no need to know, such as paths on the hub and the label.
func (j Job) ForMachine() Job {
	return Job{ID: j.ID, Command: j.Command, Outputs: j.Outputs, CPUs: j.CPUs, MemoryMB: j.MemoryMB, GPU: j.GPU,
		Minutes: j.Minutes, Image: j.Image, Tools: j.Tools, Part: j.Part, Parts: j.Parts, Item: j.Item, Attempt: j.Attempt}
}

// Beat is sent by a machine every few seconds.
type Beat struct {
	CPUs       float64  `json:"cpus"`
	MemoryMB   int64    `json:"memory_mb"`
	FreeMB     int64    `json:"free_mb"`
	MaxMinutes int      `json:"max_minutes"`
	GPU        bool     `json:"gpu"`
	Tools      bool     `json:"tools"`
	Images     []string `json:"images"`
	Paused     string   `json:"paused"`
	Jobs       []string `json:"jobs"`
	Version    string   `json:"version"`
	Arch       string   `json:"arch"`
}

var (
	NameRE  = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,30}$`)
	JobRE   = regexp.MustCompile(`^[0-9]{8}-[0-9]{6}-[0-9a-f]{8}$`)
	ImageRE = regexp.MustCompile(`^[a-z0-9][a-z0-9._-]{0,40}$`)
	LabelRE = regexp.MustCompile(`^[a-z0-9-]{1,24}$`)
)

// Home is the only directory sparebox writes to.
func Home() string {
	if h := os.Getenv("SPAREBOX_HOME"); h != "" {
		return h
	}
	h, err := os.UserHomeDir()
	if err != nil {
		h = "/nonexistent"
	}
	return filepath.Join(h, ".sparebox")
}

// Clean removes control characters from text that comes from another machine.
func Clean(s string, max int) string {
	s = strings.Map(func(r rune) rune {
		if r < 32 && r != '\t' && r != '\n' || r >= 0x7f && r < 0xa0 || r >= 0x202a && r <= 0x202e || r >= 0x2066 && r <= 0x2069 {
			return -1
		}
		return r
	}, s)
	if r := []rune(s); len(r) > max {
		s = string(r[:max])
	}
	return s
}

// WriteFile replaces a file in one step, so readers never see half of it.
func WriteFile(path string, b []byte, mode os.FileMode) error {
	f, err := os.CreateTemp(filepath.Dir(path), ".tmp-*")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	_, err = f.Write(b)
	if e := f.Chmod(mode); err == nil {
		err = e
	}
	if e := f.Close(); err == nil {
		err = e
	}
	if err != nil {
		return err
	}
	return os.Rename(f.Name(), path)
}

// Size reads an amount of memory or disk, in MB.
func Size(v string) (int64, error) {
	n := strings.TrimRight(strings.ToLower(v), "ib")
	unit := 1.0
	switch {
	case strings.HasSuffix(n, "g"):
		unit, n = 1024, strings.TrimSuffix(n, "g")
	case strings.HasSuffix(n, "m"):
		n = strings.TrimSuffix(n, "m")
	default:
		return 0, fmt.Errorf("%q: write a size such as 512m or 4g", v)
	}
	x, err := strconv.ParseFloat(n, 64)
	if err != nil || !(x > 0) || x > 1e6 {
		return 0, fmt.Errorf("%q: write a size such as 512m or 4g", v)
	}
	return int64(x * unit), nil
}
