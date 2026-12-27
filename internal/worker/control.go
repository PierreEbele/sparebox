package worker

import (
	"bufio"
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/PierreEbele/sparebox/internal/engine"
	"github.com/PierreEbele/sparebox/internal/proto"
)

// Setup creates this machine's own key and pins the identity of the hub.
func Setup(c Config, hostKey string, in io.Reader, out io.Writer) error {
	if Configured() {
		return errors.New("this machine is already set up: use \"sparebox worker set\", or \"sparebox worker remove\" first")
	}
	for _, p := range []string{"ssh", "ssh-keygen", "ssh-keyscan"} {
		if _, err := exec.LookPath(p); err != nil {
			return fmt.Errorf("%s is missing", p)
		}
	}
	if c.Engine == "" {
		if c.Engine = engine.Detect(); c.Engine == "" {
			return errors.New("neither podman nor docker is usable from this account")
		}
	}
	b := make([]byte, 5)
	rand.Read(b)
	c.Instance = hex.EncodeToString(b)
	if err := c.check(); err != nil {
		return err
	}
	pulled, err := c.try(out)
	if err != nil {
		return fmt.Errorf("this machine cannot start a box, so nothing was set up: %w", err)
	}
	_, host, _ := strings.Cut(c.Hub, "@")
	seen, err := exec.Command("ssh-keyscan", "-T", "10", "-p", strconv.Itoa(c.Port), "-t", "ed25519", "--", host).Output()
	var f []string
	for _, l := range strings.Split(string(seen), "\n") {
		if l != "" && l[0] != '#' {
			f = strings.Fields(l)
			break
		}
	}
	if err != nil || len(f) < 3 || f[1] != "ssh-ed25519" {
		return fmt.Errorf("%s did not answer on port %d", host, c.Port)
	}
	line := strings.Join(f[:3], " ")
	if hostKey != "" {
		if w := strings.Fields(hostKey); len(w) < 2 || w[1] != f[2] {
			return errors.New("the hub answered with another key than the expected one")
		}
	} else {
		p := exec.Command("ssh-keygen", "-lf", "-")
		p.Stdin = strings.NewReader(line)
		o, err := p.Output()
		w := strings.Fields(string(o))
		if err != nil || len(w) < 2 {
			return errors.New("could not read the key of the hub")
		}
		fmt.Fprintf(out, "The hub answers with this fingerprint:\n  %s\nCompare it with the one shown on the hub by:\n  ssh-keygen -lf /etc/ssh/ssh_host_ed25519_key.pub\nSame fingerprint? [y/N] ", w[1])
		a, _ := bufio.NewReader(in).ReadString('\n')
		if a = strings.ToLower(strings.TrimSpace(a)); a != "y" && a != "yes" {
			return errors.New("stopped: nothing was set up")
		}
	}
	if err := os.MkdirAll(Dir(), 0o700); err != nil {
		return err
	}
	if err := os.WriteFile(file("known_hosts"), []byte(line+"\n"), 0o600); err != nil {
		return err
	}
	os.Remove(file("key"))
	os.Remove(file("key.pub"))
	if o, err := exec.Command("ssh-keygen", "-q", "-t", "ed25519", "-N", "", "-C", "sparebox", "-f", file("key")).CombinedOutput(); err != nil {
		return fmt.Errorf("ssh-keygen: %s", o)
	}
	if err := SetFlag("pulled", pulled); err != nil {
		return err
	}
	return c.Save()
}

// try starts a box before anything is written, and tells whether the base image had to be fetched.
func (c *Config) try(out io.Writer) (pulled bool, err error) {
	ctx := context.Background()
	d, err := os.MkdirTemp("", "sparebox-")
	if err != nil {
		return false, err
	}
	defer os.RemoveAll(d)
	exe, err := os.Executable()
	if err != nil {
		return false, err
	}
	e, err := engine.New(ctx, c.Engine, c.Instance, exe, d)
	if err != nil {
		return false, err
	}
	if e.ImageID(ctx, c.Base) == "" {
		fmt.Fprintln(out, "fetching the base image...")
		if err := e.Pull(ctx, c.Base); err != nil {
			return false, err
		}
		pulled = true
	}
	return pulled, e.Try(ctx, c.Base)
}

const (
	service     = "sparebox.service"
	trayService = "sparebox-tray.service"
)

// unit asks systemd where it looks: the terminal may use another configuration folder.
func unit(service string) string {
	env, _ := exec.Command("systemctl", "--user", "show-environment").Output()
	home, _ := os.UserHomeDir()
	return unitPath(string(env), home, service)
}

func unitPath(env, home, service string) string {
	d := filepath.Join(home, ".config")
	for _, l := range strings.Split(env, "\n") {
		if v, ok := strings.CutPrefix(l, "XDG_CONFIG_HOME="); ok && filepath.IsAbs(v) {
			d = v
		}
	}
	return filepath.Join(d, "systemd", "user", service)
}

func systemctl(a ...string) error {
	o, err := exec.Command("systemctl", append([]string{"--user"}, a...)...).CombinedOutput()
	if err != nil {
		return fmt.Errorf("systemctl %s: %s", a[0], strings.TrimSpace(string(o)))
	}
	return nil
}

func ownHome() error {
	if os.Getenv("SPAREBOX_HOME") != "" {
		return errors.New("SPAREBOX_HOME is set: use \"sparebox worker run\" instead of the service")
	}
	return nil
}

func cleanExe() (string, error) {
	exe, err := os.Executable()
	if err == nil && strings.ContainsAny(exe, " %\"'\\") {
		err = errors.New("the path of sparebox contains a special character: move it first")
	}
	return exe, err
}

// On installs the service if needed, and starts it.
func On() error {
	if err := ownHome(); err != nil {
		return err
	}
	if _, err := Load(); err != nil {
		return err
	}
	exe, err := cleanExe()
	if err != nil {
		return err
	}
	u := fmt.Sprintf(`[Unit]
Description=sparebox: lends this machine's spare power
ConditionPathExists=!%%h/.sparebox/worker/off
StartLimitIntervalSec=0

[Service]
ExecStart=%s worker run
Restart=always
RestartSec=20
TimeoutStopSec=60
Nice=10

[Install]
WantedBy=default.target
`, exe)
	if err := writeUnit(service, u); err != nil {
		return err
	}
	if err := SetFlag("off", false); err != nil {
		return err
	}
	if err := SetFlag("paused", false); err != nil {
		return err
	}
	if err := systemctl("enable", service); err != nil {
		return err
	}
	return systemctl("restart", service)
}

func writeUnit(name, text string) error {
	p := unit(name)
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		return err
	}
	if err := os.WriteFile(p, []byte(text), 0o644); err != nil {
		return err
	}
	return systemctl("daemon-reload")
}

func removeUnit(name string) bool {
	if _, err := os.Stat(unit(name)); err != nil {
		return false
	}
	systemctl("disable", "--now", name)
	os.Remove(unit(name))
	systemctl("daemon-reload")
	return true
}

// TrayOn shows the icon now, and each time the desktop starts.
func TrayOn() error {
	if err := ownHome(); err != nil {
		return err
	}
	if _, err := Load(); err != nil {
		return err
	}
	if systemctl("is-active", "-q", "graphical-session.target") != nil {
		return errors.New("no desktop is open here, or it does not announce itself to systemd: start \"sparebox tray\" from its own list of programs instead")
	}
	exe, err := cleanExe()
	if err != nil {
		return err
	}
	if err := writeUnit(trayService, fmt.Sprintf(`[Unit]
Description=sparebox: icon on the desktop
PartOf=graphical-session.target
After=graphical-session.target

[Service]
ExecStart=%s tray
Restart=on-failure
RestartSec=5
Nice=10

[Install]
WantedBy=graphical-session.target
`, exe)); err != nil {
		return err
	}
	if err := systemctl("enable", trayService); err != nil {
		return err
	}
	return systemctl("restart", trayService)
}

// TrayOff removes the icon for good.
func TrayOff() error {
	if err := ownHome(); err != nil {
		return err
	}
	removeUnit(trayService)
	return nil
}

// Restart applies new settings if the service is running.
func Restart() error {
	if os.Getenv("SPAREBOX_HOME") != "" || systemctl("is-active", "-q", service) != nil {
		return nil
	}
	return systemctl("restart", service)
}

// Off stops everything now, and keeps it stopped after a reboot.
func Off() error {
	if err := ownHome(); err != nil {
		return err
	}
	if err := SetFlag("off", true); err != nil {
		return err
	}
	if _, err := os.Stat(unit(service)); err != nil {
		return nil
	}
	return systemctl("stop", service)
}

// Remove leaves nothing behind: service, boxes, images, key and settings.
func Remove(out io.Writer) error {
	c, err := Load()
	if err != nil {
		return err
	}
	if os.Getenv("SPAREBOX_HOME") == "" {
		if removeUnit(service) {
			fmt.Fprintln(out, "service removed")
		}
		if removeUnit(trayService) {
			fmt.Fprintln(out, "icon removed")
		}
	} else if s := ReadStatus(); s != nil {
		return errors.New("stop \"sparebox worker run\" first")
	}
	ctx, stop := context.WithTimeout(context.Background(), 5*time.Minute)
	defer stop()
	var left []string
	e := &engine.Engine{Kind: c.Engine, Instance: c.Instance}
	if err := e.Clean(ctx); err != nil {
		left = append(left, "boxes: "+err.Error())
	} else {
		fmt.Fprintln(out, "boxes and their files removed")
	}
	for t := range cache() {
		if e.ImageID(ctx, t) != "" {
			if err := e.RemoveImage(ctx, t); err != nil {
				left = append(left, err.Error())
			}
		}
	}
	fmt.Fprintln(out, "installed tools removed")
	if Flag("pulled") && e.ImageID(ctx, c.Base) != "" {
		if e.RemoveImage(ctx, c.Base) == nil { // refused if something else uses it
			fmt.Fprintln(out, "base image removed")
		} else {
			fmt.Fprintf(out, "base image %s kept: something else uses it\n", c.Base)
		}
	}
	ask, stop2 := context.WithTimeout(ctx, 30*time.Second)
	defer stop2()
	if err := c.ask(ask, "leave", nil, io.Discard); err != nil {
		left = append(left, fmt.Sprintf("the key on the hub: run \"sparebox machine remove %s\" there", c.Name))
	} else {
		fmt.Fprintln(out, "key revoked on the hub")
	}
	if err := os.RemoveAll(Dir()); err != nil {
		return err
	}
	os.Remove(proto.Home()) // only if empty
	fmt.Fprintln(out, "settings and private key deleted")
	if len(left) > 0 {
		return errors.New("left to do by hand:\n  " + strings.Join(left, "\n  "))
	}
	return nil
}

// Doctor starts a real box and checks from the inside that the walls hold.
func Doctor(ctx context.Context, out io.Writer) error {
	c, err := Load()
	if err != nil {
		return err
	}
	exe, err := os.Executable()
	if err != nil {
		return err
	}
	e, err := engine.New(ctx, c.Engine, c.Instance, exe, Dir())
	if err != nil {
		return err
	}
	if e.ImageID(ctx, c.Base) == "" {
		fmt.Fprintln(out, "fetching the base image...")
		if err := e.Pull(ctx, c.Base); err != nil {
			return err
		}
		SetFlag("pulled", true)
	}
	n := "sparebox-" + c.Instance + "-doctor"
	defer e.Remove(n)
	e.Remove(n)
	if err := e.Start(ctx, engine.Box{Name: n, Image: c.Base, CPUs: min(c.CPUs, 1), MemoryMB: 128}); err != nil {
		return err
	}
	bad := 0
	home, _ := os.UserHomeDir()
	for _, t := range []struct{ what, test string }{
		{"no network", `[ "$(ls /sys/class/net)" = lo ]`},
		{"no access to your files", `[ ! -e "` + home + `" ] && ! grep -q "` + home + ` " /proc/self/mountinfo`},
		{"not an administrator", `[ "$(id -u)" != 0 ] && grep -q "^CapEff:.0000000000000000$" /proc/self/status`},
		{"no way to gain rights", `grep -q "^NoNewPrivs:.1$" /proc/self/status`},
		{"system call filter on", `grep -q "^Seccomp:.2$" /proc/self/status`},
		{"no new namespaces", `! unshare -U true 2>/dev/null`},
		{"system is read-only", `! touch /usr/x 2>/dev/null && ! touch /etc/x 2>/dev/null`},
		{"memory limit on", `[ "$(cat /sys/fs/cgroup/memory.max)" = 134217728 ]`},
		{"processor limit on", `! grep -q max /sys/fs/cgroup/cpu.max`},
		{"process limit on", `[ "$(cat /sys/fs/cgroup/pids.max)" = 2000 ]`},
	} {
		code, err := e.Exec(ctx, n, nil, nil, nil, nil, "bash", "-c", t.test)
		if err != nil {
			return err
		}
		if code == 0 {
			fmt.Fprintln(out, "  ok    ", t.what)
		} else {
			fmt.Fprintln(out, "  FAILED", t.what)
			bad++
		}
	}
	if _, long := c.room(diskGB(e.Root), freeGB(e.Root)); long == "" {
		fmt.Fprintf(out, "  ok     room on the disk: %.0f GB free\n", freeGB(e.Root))
	} else {
		fmt.Fprintln(out, "  FAILED room on the disk:", long)
		bad++
	}
	if c.GPU {
		if engine.HasNvidia() {
			fmt.Fprintln(out, "  ok     graphics card found (lent only to jobs that ask for it)")
		} else {
			fmt.Fprintln(out, "  FAILED graphics card not found")
			bad++
		}
	}
	if err := c.ask(ctx, "ping", nil, io.Discard); err == nil {
		fmt.Fprintln(out, "  ok     the hub knows this machine")
	} else {
		fmt.Fprintln(out, "  FAILED the hub:", err)
		bad++
	}
	if o, _ := exec.Command("loginctl", "show-user", strconv.Itoa(os.Getuid()), "-p", "Linger", "--value").Output(); strings.TrimSpace(string(o)) == "no" {
		fmt.Fprintln(out, "  note   the service stops when you log out. On a server, run: loginctl enable-linger")
	}
	if bad > 0 {
		return fmt.Errorf("%d check(s) failed: do not lend this machine yet", bad)
	}
	return nil
}
