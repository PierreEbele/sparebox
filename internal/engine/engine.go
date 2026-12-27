// Package engine starts boxes: throwaway containers with no network and no access to the machine.
package engine

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"
)

type Engine struct {
	Kind     string // podman or docker
	Instance string // marks what belongs to this installation
	Exe      string // our own static binary, used as the first process of a box
	Seccomp  string // optional system call filter
	Root     string // where the engine stores its data
	runtime  string // what podman uses to start boxes
}

const inside = "/sparebox-init"

func (e *Engine) cmd(ctx context.Context, args ...string) *exec.Cmd {
	c := exec.CommandContext(ctx, e.Kind, args...)
	c.WaitDelay = 5 * time.Second
	return c
}

func (e *Engine) out(ctx context.Context, args ...string) (string, error) {
	c := e.cmd(ctx, args...)
	var so, se bytes.Buffer
	c.Stdout, c.Stderr = &so, &se
	if err := c.Run(); err != nil {
		m := strings.TrimSpace(se.String())
		if len(m) > 400 {
			m = m[len(m)-400:]
		}
		return "", fmt.Errorf("%s %s: %w: %s", e.Kind, args[0], err, m)
	}
	return strings.TrimSpace(so.String()), nil
}

// New checks that the engine is usable. dir is where the system call filter is written.
func New(ctx context.Context, kind, instance, exe, dir string) (*Engine, error) {
	e := &Engine{Kind: kind, Instance: instance, Exe: exe}
	var err error
	switch kind {
	case "podman":
		o, err := e.out(ctx, "info", "--format", "{{.Host.Security.Rootless}} {{.Host.CgroupsVersion}} {{with .Host.OCIRuntime}}{{.Name}}{{else}}nothing{{end}} {{.Store.GraphRoot}}")
		if err != nil {
			return nil, err
		}
		f := strings.SplitN(o, " ", 4)
		if len(f) < 4 || f[0] != "true" {
			return nil, errors.New("podman must run without administrator rights: start sparebox from a normal account")
		}
		if f[1] != "v2" {
			return nil, errors.New("cgroups v2 is needed to enforce limits")
		}
		e.runtime, e.Root = f[2], f[3]
		if e.Seccomp, err = tighten(dir); err != nil {
			return nil, err
		}
	case "docker":
		if e.Root, err = e.out(ctx, "info", "--format", "{{.DockerRootDir}}"); err != nil {
			return nil, err
		}
	default:
		return nil, fmt.Errorf("unknown engine %q: use podman or docker", kind)
	}
	return e, nil
}

// Root is where an engine stores its data.
func Root(ctx context.Context, kind string) (string, error) {
	f := map[string]string{"podman": "{{.Store.GraphRoot}}", "docker": "{{.DockerRootDir}}"}[kind]
	if f == "" {
		return "", errors.New("unknown engine")
	}
	return (&Engine{Kind: kind}).out(ctx, "info", "--format", f)
}

// Detect prefers podman, which needs no administrator rights.
func Detect() string {
	for _, k := range []string{"podman", "docker"} {
		if p, err := exec.LookPath(k); err == nil && exec.Command(p, "info").Run() == nil {
			return k
		}
	}
	return ""
}

// tighten removes from podman's own filter the calls that only help to attack the kernel:
// new namespaces, mounts, and access to other processes.
func tighten(dir string) (string, error) {
	var raw []byte
	for _, p := range []string{"/etc/containers/seccomp.json", "/usr/share/containers/seccomp.json"} {
		if b, err := os.ReadFile(p); err == nil {
			raw = b
			break
		}
	}
	if raw == nil {
		return "", nil // podman falls back to its built-in filter
	}
	var p map[string]any
	if err := json.Unmarshal(raw, &p); err != nil {
		return "", nil
	}
	drop := []string{"clone", "clone3", "fsconfig", "fsmount", "fsopen", "fspick", "keyctl", "add_key", "request_key", "mount",
		"mount_setattr", "move_mount", "name_to_handle_at", "open_tree", "pivot_root", "process_vm_readv", "process_vm_writev",
		"ptrace", "setns", "umount", "umount2", "unshare", "io_uring_setup", "io_uring_enter", "io_uring_register",
		"userfaultfd", "bpf", "perf_event_open"}
	rules, _ := p["syscalls"].([]any)
	for _, r := range rules {
		m, _ := r.(map[string]any)
		if m == nil || m["action"] != "SCMP_ACT_ALLOW" {
			continue
		}
		names, _ := m["names"].([]any)
		m["names"] = slices.DeleteFunc(names, func(n any) bool { s, _ := n.(string); return slices.Contains(drop, s) })
	}
	rules = slices.DeleteFunc(rules, func(r any) bool {
		m, _ := r.(map[string]any)
		n, _ := m["names"].([]any)
		return m != nil && len(n) == 0
	})
	// clone stays allowed for threads and processes, not for new namespaces.
	p["syscalls"] = append(rules, map[string]any{"names": []string{"clone"}, "action": "SCMP_ACT_ALLOW",
		"args": []any{map[string]any{"index": 0, "value": 0x7E020000, "valueTwo": 0, "op": "SCMP_CMP_MASKED_EQ"}}})
	b, err := json.Marshal(p)
	if err != nil {
		return "", err
	}
	f := filepath.Join(dir, "seccomp.json")
	return f, os.WriteFile(f, b, 0o600)
}

// user is an identity that exists nowhere on the machine.
func (e *Engine) user() string {
	if e.Kind == "docker" {
		return "61000:61000" // docker shares numbers with the machine: pick an unused one
	}
	return "1000:1000" // podman maps it to a subordinate number
}

func (e *Engine) common(name string) []string {
	a := []string{"--name=" + name, "--label=sparebox=" + e.Instance, "--hostname=sparebox", "--pull=never",
		"--network=none", "--cap-drop=all", "--security-opt=no-new-privileges", "--log-driver=none", "--ipc=private",
		"--cpu-shares=128", "--volume=" + e.Exe + ":" + inside + ":ro,z", "--entrypoint=" + inside}
	if e.Kind == "podman" {
		// Number 0 of the box is not even the account that runs podman.
		a = append(a, "--uidmap=0:1:65535", "--gidmap=0:1:65535", "--http-proxy=false",
			"--passwd-entry=sparebox:*:$UID:$GID:sparebox:/work:/bin/sh")
	}
	if e.Seccomp != "" {
		a = append(a, "--security-opt=seccomp="+e.Seccomp)
	}
	return a
}

type Box struct {
	Name     string
	Image    string
	CPUs     float64
	MemoryMB int64
	GPU      bool
	Env      []string
}

func limits(cpus float64, mem int64) []string {
	return []string{"--cpus=" + strconv.FormatFloat(cpus, 'f', 2, 64), fmt.Sprintf("--memory=%dm", mem),
		fmt.Sprintf("--memory-swap=%dm", mem), "--pids-limit=2000"}
}

// Try starts a box and removes it, to know whether this machine can really run a job.
func (e *Engine) Try(ctx context.Context, image string) error {
	ctx, done := context.WithTimeout(ctx, 2*time.Minute)
	defer done()
	n := "sparebox-" + e.Instance + "-try"
	e.Remove(n)
	defer e.Remove(n)
	err := e.Start(ctx, Box{Name: n, Image: image, CPUs: 0.5, MemoryMB: 128})
	if err == nil {
		var code int
		if code, err = e.Exec(ctx, n, nil, nil, nil, nil, "true"); err == nil && code != 0 {
			err = fmt.Errorf("the box started, but a command in it ended with code %d", code)
		}
	}
	if err != nil && e.Kind == "podman" && e.runtime != "crun" {
		err = fmt.Errorf("%w\nPodman starts its boxes with %s here. Installing the package \"crun\" may be enough", err, e.runtime)
	}
	return err
}

// Start creates the work volume and the box. The box does nothing until Exec.
func (e *Engine) Start(ctx context.Context, b Box) error {
	if _, err := e.out(ctx, "volume", "create", "--label", "sparebox="+e.Instance, b.Name); err != nil {
		return err
	}
	if _, err := e.helper(ctx, b.Name, b.Image, []string{"CHOWN", "DAC_OVERRIDE", "FOWNER"}, "rw", "box-own", "/work", e.user()); err != nil {
		return err
	}
	a := append([]string{"run", "-d"}, e.common(b.Name)...)
	a = append(a, limits(b.CPUs, b.MemoryMB)...)
	a = append(a, "--read-only", "--user="+e.user(), "--workdir=/work", "--volume="+b.Name+":/work:"+e.mode("rw"),
		fmt.Sprintf("--tmpfs=/tmp:rw,nosuid,nodev,size=%dm,mode=1777", max(b.MemoryMB/2, 64)),
		"--env=HOME=/work", "--env=USER=sparebox", "--env=SPAREBOX=1")
	shm := max(min(b.MemoryMB/4, 2048), 64)
	if e.Kind == "podman" {
		a = append(a, "--read-only-tmpfs=false", fmt.Sprintf("--tmpfs=/dev/shm:rw,nosuid,nodev,noexec,size=%dm,mode=1777", shm))
	} else {
		a = append(a, fmt.Sprintf("--shm-size=%dm", shm))
	}
	for _, v := range b.Env {
		a = append(a, "--env="+v)
	}
	if b.GPU {
		g, err := nvidia()
		if err != nil {
			return err
		}
		a = append(a, g...)
	}
	_, err := e.out(ctx, append(a, b.Image, "box-init")...)
	return err
}

// mode keeps what an image has in /work out of the volume. Podman hands "nocopy" over to runc, whose
// recent versions refuse it: there, box-own empties the volume instead, before anything uses it.
func (e *Engine) mode(m string) string {
	if e.Kind == "docker" {
		m += ",nocopy"
	}
	return m
}

// helper runs one of our own commands on a work volume, with the few extra rights it needs.
func (e *Engine) helper(ctx context.Context, vol, image string, caps []string, mode string, args ...string) (string, error) {
	a := append([]string{"run", "--rm"}, e.common(fmt.Sprintf("%s-h%d", vol, time.Now().UnixNano()%1e9))...)
	a = append(a, limits(1, 256)...)
	a = append(a, "--read-only", "--user=0:0", "--volume="+vol+":/work:"+e.mode(mode))
	for _, c := range caps {
		a = append(a, "--cap-add="+c)
	}
	i := slices.Index(a, "--log-driver=none") // its answer must come back
	a = slices.Delete(a, i, i+1)
	return e.out(ctx, append(append(a, image), args...)...)
}

// DiskMB measures a work volume from outside the box, so a job cannot lie about it.
func (e *Engine) DiskMB(ctx context.Context, vol, image string) (int64, error) {
	o, err := e.helper(ctx, vol, image, []string{"DAC_READ_SEARCH"}, "ro", "box-du", "/work")
	if err != nil {
		return 0, err
	}
	return strconv.ParseInt(o, 10, 64)
}

// StartPrep creates the box that installs tools. It may write to its own system and talk to the
// filtering proxy, but never sees a project.
func (e *Engine) StartPrep(ctx context.Context, b Box, proxyDir string) error {
	a := append([]string{"run", "-d"}, e.common(b.Name)...)
	a = append(a, limits(b.CPUs, b.MemoryMB)...)
	a = append(a, "--user=0:0", "--volume="+proxyDir+":/proxy:rw,z")
	for _, c := range []string{"CHOWN", "DAC_OVERRIDE", "FOWNER", "SETUID", "SETGID"} {
		a = append(a, "--cap-add="+c)
	}
	_, err := e.out(ctx, append(a, b.Image, "box-init", "/proxy/s")...)
	return err
}

// Exec runs a command in a box. The returned code is the one of the command.
func (e *Engine) Exec(ctx context.Context, name string, env []string, in io.Reader, out, errw io.Writer, args ...string) (int, error) {
	a := []string{"exec"}
	if in != nil {
		a = append(a, "-i")
	}
	for _, v := range env {
		a = append(a, "--env="+v)
	}
	c := e.cmd(ctx, append(append(a, name), args...)...)
	c.Stdin, c.Stdout, c.Stderr = in, out, errw
	err := c.Run()
	var x *exec.ExitError
	if errors.As(err, &x) && x.ExitCode() >= 0 {
		return x.ExitCode(), nil
	}
	return 0, err
}

// Self is the path of our binary inside a box.
func (e *Engine) Self() string { return inside }

func (e *Engine) Commit(ctx context.Context, name, tag string) error {
	_, err := e.out(ctx, "commit", "--change", "ENV NODE_PATH=/usr/local/lib/node_modules:/usr/lib/node_modules:/usr/share/nodejs",
		"--change", "LABEL sparebox="+e.Instance, name, tag)
	return err
}

func (e *Engine) Remove(names ...string) {
	ctx, done := context.WithTimeout(context.Background(), 60*time.Second)
	defer done()
	for _, n := range names {
		e.out(ctx, "rm", "-f", n)
		e.out(ctx, "volume", "rm", "-f", n)
	}
}

// Clean removes every box and volume left by this installation, never anything else.
func (e *Engine) Clean(ctx context.Context) error {
	f := "label=sparebox=" + e.Instance
	o, err := e.out(ctx, "ps", "-aq", "--filter", f)
	if err != nil {
		return err
	}
	for _, i := range strings.Fields(o) {
		if _, err := e.out(ctx, "rm", "-f", i); err != nil {
			return err
		}
	}
	if o, err = e.out(ctx, "volume", "ls", "-q", "--filter", f); err != nil {
		return err
	}
	for _, i := range strings.Fields(o) {
		if _, err := e.out(ctx, "volume", "rm", "-f", i); err != nil {
			return err
		}
	}
	return nil
}

// ImageID returns "" when the image is not on this machine.
func (e *Engine) ImageID(ctx context.Context, ref string) string {
	o, _ := e.out(ctx, "image", "inspect", "--format", "{{.Id}}", ref)
	return strings.TrimPrefix(o, "sha256:")
}

func (e *Engine) ImageMB(ctx context.Context, ref string) int64 {
	o, _ := e.out(ctx, "image", "inspect", "--format", "{{.Size}}", ref)
	n, _ := strconv.ParseInt(o, 10, 64)
	return n >> 20
}

func (e *Engine) Pull(ctx context.Context, ref string) error {
	_, err := e.out(ctx, "pull", "-q", ref)
	return err
}

func (e *Engine) RemoveImage(ctx context.Context, ref string) error {
	_, err := e.out(ctx, "rmi", ref)
	return err
}

// Cgroup finds where the kernel accounts for a box.
func (e *Engine) Cgroup(ctx context.Context, name string) string {
	pid, err := e.out(ctx, "inspect", "--format", "{{.State.Pid}}", name)
	if err != nil {
		return ""
	}
	b, err := os.ReadFile("/proc/" + pid + "/cgroup")
	if err != nil {
		return ""
	}
	_, p, ok := strings.Cut(strings.TrimSpace(string(b)), "0::")
	if !ok || p == "/" {
		return ""
	}
	return filepath.Join("/sys/fs/cgroup", strings.TrimSuffix(p, "/container"))
}

// Used reads what a box consumed since it started, in seconds of processor and in MB of memory at its
// highest. The kernel counts it outside the box, which can neither see nor change it. A nil means unknown.
func Used(cgroup string) (cpu *float64, peak *int64) {
	if cgroup == "" {
		return nil, nil
	}
	b, _ := os.ReadFile(cgroup + "/cpu.stat")
	for l := range strings.Lines(string(b)) {
		if v, ok := strings.CutPrefix(l, "usage_usec "); ok {
			if n, err := strconv.ParseInt(strings.TrimSpace(v), 10, 64); err == nil {
				s := float64(n) / 1e6
				cpu = &s
			}
		}
	}
	b, _ = os.ReadFile(cgroup + "/memory.peak") // Linux 5.19 or later
	if n, err := strconv.ParseInt(strings.TrimSpace(string(b)), 10, 64); err == nil {
		n = (n + 1<<20 - 1) >> 20
		peak = &n
	}
	return cpu, peak
}

// nvidia gives the driver to one box. Only computing: no display, no OpenGL, no Vulkan.
func nvidia() ([]string, error) {
	var a []string
	for _, d := range []string{"/dev/nvidia0", "/dev/nvidiactl", "/dev/nvidia-uvm"} {
		if _, err := os.Stat(d); err != nil {
			return nil, errors.New("the NVIDIA card is not available")
		}
		a = append(a, "--device="+d)
	}
	o, err := exec.Command("/sbin/ldconfig", "-p").Output()
	if err != nil {
		return nil, err
	}
	want := []string{"libcuda.so.1", "libnvidia-encode.so.1", "libnvcuvid.so.1", "libnvidia-ml.so.1", "libnvidia-ptxjitcompiler.so.1"}
	for _, l := range strings.Split(string(o), "\n") {
		n, p, ok := strings.Cut(strings.TrimSpace(l), " => ")
		n, kind, _ := strings.Cut(n, " ")
		if i := slices.Index(want, n); ok && i >= 0 && strings.Contains(kind, "64") {
			if r, err := filepath.EvalSymlinks(p); err == nil {
				a = append(a, "--volume="+r+":/opt/nvidia/"+n+":ro")
				want = slices.Delete(want, i, i+1)
			}
		}
	}
	if slices.Contains(want, "libcuda.so.1") {
		return nil, errors.New("libcuda.so.1 not found")
	}
	if p, err := exec.LookPath("nvidia-smi"); err == nil {
		if p, err = filepath.EvalSymlinks(p); err == nil {
			a = append(a, "--volume="+p+":/usr/local/bin/nvidia-smi:ro")
		}
	}
	return append(a, "--env=LD_LIBRARY_PATH=/opt/nvidia", "--env=SPAREBOX_GPU=1"), nil
}

// HasNvidia tells whether a graphics card can be lent.
func HasNvidia() bool { _, err := nvidia(); return err == nil }
