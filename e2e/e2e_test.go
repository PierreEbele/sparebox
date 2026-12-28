//go:build e2e

// Package e2e runs a real hub (SSH server in a container) and real machines on this computer.
// It only touches containers, images and volumes that it created. Run it with: make e2e
package e2e

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/PierreEbele/sparebox/internal/worker"
)

const hubImage = "localhost/sparebox-e2e-hub"

var (
	hubName = fmt.Sprintf("sparebox-e2e-hub-%d", os.Getpid())
	bin     string
	port    string
)

func sh(name string, a ...string) (string, error) {
	b, err := exec.Command(name, a...).CombinedOutput()
	return strings.TrimSpace(string(b)), err
}

func TestMain(m *testing.M) {
	os.Exit(func() int {
		d, err := os.MkdirTemp("", "sparebox-e2e")
		if err != nil {
			panic(err)
		}
		defer os.RemoveAll(d)
		must := func(o string, err error) string {
			if err != nil {
				panic(o + err.Error())
			}
			return o
		}
		bin = filepath.Join(d, "sparebox")
		c := exec.Command("go", "build", "-o", bin, "../cmd/sparebox")
		c.Env = append(os.Environ(), "CGO_ENABLED=0")
		b, err := c.CombinedOutput()
		must(string(b), err)
		os.Chmod(d, 0o755)
		if _, err := sh("podman", "image", "exists", hubImage); err != nil {
			must(sh("podman", "build", "-q", "-t", hubImage, "."))
		}
		sh("podman", "rm", "-f", "-t", "0", hubName)
		must(sh("podman", "run", "-d", "--name", hubName, "-p", "127.0.0.1::22", "-v", bin+":/usr/local/bin/sparebox:ro,z", hubImage))
		defer sh("podman", "rm", "-f", "-t", "0", hubName)
		_, port, _ = strings.Cut(must(sh("podman", "port", hubName, "22")), ":")
		return m.Run()
	}())
}

// hub runs a script on the hub, as the account of the agents.
func hub(t *testing.T, script string) (string, int) {
	t.Helper()
	c := exec.Command("podman", "exec", "-u", "hub", "-w", "/home/hub", hubName, "timeout", "150", "bash", "-c", script)
	b, err := c.CombinedOutput()
	if err != nil && c.ProcessState == nil {
		t.Fatal(err)
	}
	return string(b), c.ProcessState.ExitCode()
}

type machine struct {
	t      *testing.T
	name   string
	engine string
	home   string
	id     string
	cmd    *exec.Cmd
	log    *bytes.Buffer
}

func (m *machine) do(a ...string) string {
	m.t.Helper()
	c := exec.Command(bin, append([]string{"worker"}, a...)...)
	c.Env = append(os.Environ(), "SPAREBOX_HOME="+m.home)
	b, err := c.CombinedOutput()
	if err != nil {
		m.t.Fatalf("worker %v: %v\n%s", a, err, b)
	}
	return string(b)
}

func lend(t *testing.T, name, engine string, settings ...string) *machine {
	t.Helper()
	if _, err := exec.LookPath(engine); err != nil {
		t.Skip(engine + " is missing")
	}
	m := &machine{t: t, name: name, engine: engine, home: t.TempDir(), log: new(bytes.Buffer)}
	key, code := hub(t, "cat /etc/ssh/ssh_host_ed25519_key.pub")
	if code != 0 {
		t.Fatal(key)
	}
	o := m.do(append([]string{"setup", "--hub", "hub@127.0.0.1", "--port", port, "--name", name, "--engine", engine, "--host-key", key,
		"cpus=1", "memory=1g", "min-free=2g", "busy=100"}, settings...)...)
	add := regexp.MustCompile(`sparebox machine add .*`).FindString(o)
	if o, code := hub(t, add); code != 0 {
		t.Fatal(o)
	}
	b, _ := os.ReadFile(filepath.Join(m.home, "worker", "config.json"))
	var c struct{ Instance string }
	json.Unmarshal(b, &c)
	m.id = c.Instance
	m.start()
	t.Cleanup(func() {
		m.stop(syscall.SIGTERM)
		hub(t, "sparebox machine remove "+name)
		if o, _ := sh(engine, "ps", "-aq", "--filter", "label=sparebox="+m.id); o != "" {
			t.Errorf("boxes left behind: %s", o)
		}
		if o, _ := sh(engine, "volume", "ls", "-q", "--filter", "label=sparebox="+m.id); o != "" {
			t.Errorf("volumes left behind: %s", o)
		}
		o, _ := sh(engine, "images", "-q", "localhost/sparebox-tools-"+m.id)
		for _, i := range strings.Fields(o) {
			sh(engine, "rmi", i)
		}
		if t.Failed() {
			t.Logf("log of %s:\n%s", name, m.log)
		}
	})
	return m
}

func (m *machine) launch() {
	m.cmd = exec.Command(bin, "worker", "run")
	m.cmd.Env = append(os.Environ(), "SPAREBOX_HOME="+m.home)
	m.cmd.Stderr = m.log
	if err := m.cmd.Start(); err != nil {
		m.t.Fatal(err)
	}
}

func (m *machine) start() {
	m.launch()
	m.until("ready", func() bool {
		o, _ := hub(m.t, "sparebox status")
		return regexp.MustCompile(`(?m)^  ` + m.name + ` +(ready|[0-9]+ running)`).MatchString(o)
	})
}

func (m *machine) stop(s syscall.Signal) {
	if m.cmd != nil {
		m.cmd.Process.Signal(s)
		m.cmd.Wait()
		m.cmd = nil
	}
}

func (m *machine) until(what string, f func() bool) {
	m.t.Helper()
	for end := time.Now().Add(60 * time.Second); time.Now().Before(end); time.Sleep(300 * time.Millisecond) {
		if f() {
			return
		}
	}
	m.t.Fatalf("still waiting for: %s\n%s", what, m.log)
}

func want(t *testing.T, script string, code int, parts ...string) string {
	t.Helper()
	o, c := hub(t, script)
	if c != code {
		t.Errorf("%s\ncode %d, want %d\n%s", script, c, code, o)
	}
	for _, p := range parts {
		if !strings.Contains(o, p) {
			t.Errorf("%s\nmissing %q in:\n%s", script, p, o)
		}
	}
	return o
}

const run = "sparebox run -c 0.5 -m 256m -t 5 "

func engines(t *testing.T, f func(t *testing.T, engine string)) {
	for _, e := range []string{"podman", "docker"} {
		t.Run(e, func(t *testing.T) { t.Parallel(); f(t, e) })
	}
}

func TestIsolation(t *testing.T) {
	secret := filepath.Join(t.TempDir(), "secret-of-the-machine")
	os.WriteFile(secret, []byte("x"), 0o644)
	l, err := net.Listen("tcp", "0.0.0.0:0") // something listening on the machine
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	_, p, _ := net.SplitHostPort(l.Addr().String())
	t.Run("group", func(t *testing.T) {
		engines(t, func(t *testing.T, e string) {
			m := lend(t, "iso-"+e, e)
			on := run + "--on " + m.name + " "
			dir := "p-" + m.name
			hub(t, "mkdir -p "+dir+"/sub; echo hello > "+dir+"/sub/in; echo TOKEN > "+dir+"/.env")
			if o := m.do("check"); strings.Contains(o, "FAILED") || strings.Count(o, "  ok ") < 11 {
				t.Errorf("check:\n%s", o)
			}
			t.Run("files", func(t *testing.T) {
				o := want(t, on+"-d "+dir+" -r out -- 'cat sub/in; ls -A; mkdir out; echo done > out/r; ln -s /etc/passwd out/l; exit 7'", 7,
					"hello", "left out: .env", "received out/r", "ignored out/l")
				if strings.Contains(o, "TOKEN") || strings.Contains(o, "\n.env\n") {
					t.Error("the secret was sent")
				}
				want(t, "cat "+dir+"/out/r", 0, "done")
			})
			t.Run("machine", func(t *testing.T) {
				home, _ := os.UserHomeDir()
				want(t, on+fmt.Sprintf("-d %s -- 'ls -d %s %s /var/run/docker.sock /dev/nvidia0 /dev/sda 2>/dev/null; ls /home /root /mnt /media 2>/dev/null; find / -name secret-of-the-machine 2>/dev/null; echo end'", dir, home, secret), 0, "end")
				o, _ := hub(t, on+fmt.Sprintf("-d %s -- 'ls -d %s %s 2>/dev/null; find / -name secret-of-the-machine 2>/dev/null; env; cat /etc/passwd; id'", dir, home, secret))
				u := filepath.Base(home)
				if strings.Contains(o, "secret-of") || regexp.MustCompile(`\b`+regexp.QuoteMeta(u)+`\b`).MatchString(o) {
					t.Errorf("the box knows about this machine:\n%s", o)
				}
			})
			t.Run("network", func(t *testing.T) {
				var tries []string
				for _, a := range localAddrs() {
					tries = append(tries, a+"/"+p)
				}
				tries = append(tries, "1.1.1.1/443", "10.0.2.2/"+p, "169.254.169.254/80", "172.17.0.1/"+p)
				script := "for a in " + strings.Join(tries, " ") + "; do timeout 2 bash -c \"echo > /dev/tcp/$a\" 2>/dev/null && echo REACHED $a; done; echo; echo tried"
				o := want(t, on+"-d "+dir+" -- '"+script+"'", 0, "tried")
				if strings.Contains(o, "REACHED") {
					t.Error(o)
				}
			})
			t.Run("limits", func(t *testing.T) {
				for range 6 { // the box itself must survive every time
					want(t, on+"-d "+dir+" -- 'head -c 400m /dev/zero | tail'", 137, "ran out of memory")
				}
				want(t, on+"-d "+dir+" -- 'head -c 400m /dev/zero > /tmp/x; echo wrote $?'", 0, "wrote")
				o := want(t, on+"-d "+dir+" -- 's=$(date +%s%N); a=$(cut -d\" \" -f2 /sys/fs/cgroup/cpu.stat | head -1); (timeout 4 sh -c \"while :; do :; done\" & timeout 4 sh -c \"while :; do :; done\"; wait); b=$(cut -d\" \" -f2 /sys/fs/cgroup/cpu.stat | head -1); echo used $(( (b-a)*1000*100/($(date +%s%N)-s) ))%'", 0, "used")
				var pc int
				fmt.Sscanf(o[strings.Index(o, "used "):], "used %d%%", &pc)
				if pc < 30 || pc > 60 {
					t.Errorf("used %d%% of a core instead of 50%%", pc)
				}
				want(t, "sparebox run -c 1 -m 900m -t 5 --on "+m.name+" -d "+dir+" -- 'for i in $(seq 2500); do sleep 20 & done 2>&1 | grep -m1 -o \"Resource temporarily unavailable\"; kill $(jobs -p) 2>/dev/null; true'", 0, "Resource temporarily unavailable")
			})
			t.Run("clean", func(t *testing.T) {
				hub(t, on+"-d "+dir+" -- 'echo left > /work/left; echo left > /tmp/left'")
				o := want(t, on+"-d "+dir+" -- 'ls /work/left /tmp/left 2>&1; true'", 0)
				if strings.Count(o, "No such file") != 2 {
					t.Error("the next job sees the previous one:", o)
				}
			})
		})
	})
}

func localAddrs() (out []string) {
	is, _ := net.InterfaceAddrs()
	for _, i := range is {
		if n, ok := i.(*net.IPNet); ok && n.IP.To4() != nil && !n.IP.IsLoopback() {
			out = append(out, n.IP.String())
		}
	}
	return
}

func TestTools(t *testing.T) {
	served := false
	l, err := net.Listen("tcp", "0.0.0.0:0")
	if err != nil {
		t.Fatal(err)
	}
	go http.Serve(l, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { served = true; io.WriteString(w, "local") }))
	defer l.Close()
	t.Run("group", func(t *testing.T) {
		engines(t, func(t *testing.T, e string) {
			m := lend(t, "tools-"+e, e)
			on := "sparebox run -c 1 -m 256m -t 5 --on " + m.name + " -d t-" + m.name
			hub(t, "mkdir t-"+m.name+"; printf 'apt: jq\\npip: six==1.17.0\\n' > t-"+m.name+"/sparebox.tools")
			c := " -- 'echo {\\\"a\\\":42} | jq .a; python3 -c \"import six; print(six.__version__)\"; ls /sys/class/net'"
			o := want(t, on+c, 0, "first use of these tools", "42\n1.17.0\nlo\n")
			t0 := time.Now()
			if o = want(t, on+c, 0, "42\n1.17.0\nlo\n"); strings.Contains(o, "first use") {
				t.Error("installed twice")
			}
			t.Logf("second run: %s", time.Since(t0).Round(100*time.Millisecond))
			want(t, "printf 'apt: jq; id\\n' > t-"+m.name+"/bad; "+on+" --tools t-"+m.name+"/bad -- true", 1, "not a package name")
			want(t, "printf 'apt: no-such-package-here\\n' > t-"+m.name+"/bad; "+on+" --tools t-"+m.name+"/bad -- true", 75, "installing the tools failed", "Unable to locate package")
		})
	})
	if served {
		t.Error("the local network was reached")
	}
}

func TestFailures(t *testing.T) {
	m := lend(t, "fail", "podman", "disk=1g")
	hub(t, "mkdir f; echo x > f/x")
	on := run + "-d f "
	t.Run("cancel", func(t *testing.T) {
		o, _ := hub(t, on+"--detach -- 'echo go; sleep 300' 2>/dev/null")
		id := strings.TrimSpace(o)
		m.until("log", func() bool { o, _ := hub(t, "sparebox logs "+id); return strings.Contains(o, "go") })
		t0 := time.Now()
		want(t, "sparebox cancel "+id+"; sparebox wait "+id, 130, "cancelled")
		if d := time.Since(t0); d > 15*time.Second {
			t.Error("slow to cancel:", d)
		}
	})
	t.Run("agent dies", func(t *testing.T) {
		hub(t, "("+on+"-- 'sleep 300' & echo $! > pid; sleep 6; kill -9 $(cat pid)) >/dev/null 2>&1")
		m.until("box gone", func() bool { o, _ := sh("podman", "ps", "-q", "--filter", "label=sparebox="+m.id); return o == "" })
	})
	t.Run("disk", func(t *testing.T) {
		want(t, on+"-- 'head -c 1500m /dev/zero > big; sleep 90'", 122, "too much disk")
	})
	t.Run("nobody", func(t *testing.T) {
		want(t, "sparebox run -c 64 -d f -- true", 75, "lends 1 cores")
		want(t, "sparebox run --gpu -c 1 -m 256m -d f -- true", 75, "graphics card")
		want(t, "sparebox run -d ~ -- true", 1, "not a whole account")
	})
	t.Run("network cut", func(t *testing.T) {
		o, _ := hub(t, on+"-r out --detach -- 'for i in $(seq 12); do echo line $i; sleep 1; done; echo ok > out' 2>/dev/null")
		id := strings.TrimSpace(o)
		m.until("log", func() bool { o, _ := hub(t, "sparebox logs "+id); return strings.Contains(o, "line 2") })
		sh("podman", "exec", hubName, "pkill", "-f", "sshd-session")
		o = want(t, "sparebox wait "+id+"; cat f/out", 0, "line 1\n", "line 12\n", "received out", "ok")
		if strings.Count(o, "line 5\n") != 1 {
			t.Error("lines lost or repeated:", o)
		}
	})
	t.Run("machine dies", func(t *testing.T) {
		start := func(x string) string {
			o, _ := hub(t, on+x+" --detach -- 'echo go; sleep 8; echo end' 2>/dev/null")
			return strings.TrimSpace(o)
		}
		a, b := start(""), start("--retry")
		for _, id := range []string{a, b} {
			m.until("log", func() bool { o, _ := hub(t, "sparebox logs "+id); return strings.Contains(o, "go") })
		}
		time.Sleep(20 * time.Second / 4)
		m.stop(syscall.SIGKILL)
		time.Sleep(10 * time.Second)
		m.start()
		want(t, "sparebox wait "+a, 75)
		want(t, "sparebox wait "+b, 0, "end")
	})
	t.Run("turned off", func(t *testing.T) {
		o, _ := hub(t, on+"--detach -- 'echo go; sleep 300' 2>/dev/null")
		id := strings.TrimSpace(o)
		m.until("log", func() bool { o, _ := hub(t, "sparebox logs "+id); return strings.Contains(o, "go") })
		m.stop(syscall.SIGTERM)
		want(t, "sparebox wait "+id, 75, "turned off")
		want(t, on+"-- true", 75, "is off")
		m.start()
	})
	t.Run("pause", func(t *testing.T) {
		m.do("pause")
		m.until("paused", func() bool { o, _ := hub(t, "sparebox status"); return strings.Contains(o, "paused by its owner") })
		o, _ := hub(t, on+"--detach -- echo later 2>/dev/null")
		time.Sleep(4 * time.Second)
		if o, _ := hub(t, "sparebox status"); !strings.Contains(o, "queued") {
			t.Error("took a job while paused", o)
		}
		m.do("resume")
		want(t, "sparebox wait "+strings.TrimSpace(o), 0, "later")
	})
}

func TestSeveralMachines(t *testing.T) {
	a := lend(t, "one", "podman")
	b := lend(t, "two", "podman")
	hub(t, "mkdir -p s/in; for i in 1 2 3 4 5 6; do echo $i > s/in/$i.txt; done")
	o := want(t, "sparebox run -c 1 -m 256m -d s -r out --each 'in/*.txt' -- 'ls in | wc -l; mkdir out; sleep 3; n=$(cat $SPAREBOX_ITEM); echo $((n*n)) > out/$n; echo $n > out/same.txt'", 0,
		"runs on one", "runs on two", "6 of 6")
	want(t, "cat s/out/[1-6] | tr '\\n' ' '; ls s/out | grep -c same", 0, "1 4 9 16 25 36", "6")
	want(t, "sparebox run -c 1 -m 256m -d s --split 3 -- '[ $SPAREBOX_PART != 2 ] || { echo broken; exit 5; }'", 5, "part 2 failed with code 5", "broken")
	_, _ = a, b
	_ = o
	t.Run("forbidden", func(t *testing.T) {
		ssh := func(req string) string {
			o, _ := sh("ssh", "-F", "none", "-i", filepath.Join(a.home, "worker", "key"), "-p", port, "-o", "BatchMode=yes", "-o", "IdentitiesOnly=yes",
				"-o", "UserKnownHostsFile="+filepath.Join(a.home, "worker", "known_hosts"), "hub@127.0.0.1", req)
			return o
		}
		for _, r := range []string{"id", "bash -i", "sparebox status", "cat .ssh/authorized_keys", "ping; id"} {
			if o := ssh(r); o != "sparebox: refused" {
				t.Errorf("%s: %q", r, o)
			}
		}
		o, err := sh("ssh", "-F", "none", "-i", filepath.Join(a.home, "worker", "key"), "-p", port, "-o", "BatchMode=yes", "-o", "ExitOnForwardFailure=yes",
			"-o", "UserKnownHostsFile="+filepath.Join(a.home, "worker", "known_hosts"), "-R", "0:127.0.0.1:1", "hub@127.0.0.1", "ping")
		if err == nil {
			t.Error("port forwarding allowed", o)
		}
	})
}

func TestMCP(t *testing.T) {
	lend(t, "agent", "podman")
	hub(t, "mkdir m")
	in := []string{
		`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-06-18"}}`,
		`{"jsonrpc":"2.0","method":"notifications/initialized"}`,
		`{"jsonrpc":"2.0","id":2,"method":"tools/list"}`,
		`{"jsonrpc":"2.0","id":3,"method":"tools/call","params":{"name":"run","arguments":{"dir":"/home/hub/m","command":"echo hi > r; echo said","results":["r"],"cpus":0.5,"memory_mb":256}}}`,
	}
	o := want(t, "(printf '%s\\n' '"+strings.Join(in, "' '")+"'; sleep 12) | sparebox mcp; cat m/r", 0, "said", "received r", "\nhi")
	var ids []float64
	for _, l := range strings.Split(o, "\n") {
		var r struct{ ID float64 }
		if json.Unmarshal([]byte(l), &r) == nil && r.ID > 0 {
			ids = append(ids, r.ID)
		}
	}
	if !slices.Equal(ids, []float64{1, 2, 3}) {
		t.Errorf("answers: %v", ids)
	}
}

func TestRemove(t *testing.T) {
	m := lend(t, "gone", "podman")
	hub(t, "mkdir g; echo 'apt: jq' > g/sparebox.tools")
	want(t, "sparebox run -c 1 -m 256m -d g -- jq --version", 0, "jq-")
	m.stop(syscall.SIGTERM)
	o := m.do("remove")
	if !strings.Contains(o, "key revoked") {
		t.Error(o)
	}
	if o, _ := hub(t, "cat .ssh/authorized_keys; sparebox status"); strings.Contains(o, "sparebox:gone") || regexp.MustCompile(`(?m)^  gone`).MatchString(o) {
		t.Error("still known by the hub:", o)
	}
	if _, err := os.Stat(filepath.Join(m.home, "worker")); err == nil {
		t.Error("settings left")
	}
	if o, _ := sh("podman", "images", "-q", "localhost/sparebox-tools-"+m.id); o != "" {
		t.Error("image left")
	}
}

func TestGraphicsCard(t *testing.T) {
	if _, err := os.Stat("/dev/nvidia0"); err != nil {
		t.Skip("no NVIDIA card")
	}
	lend(t, "card", "podman", "gpu=on")
	hub(t, "mkdir c")
	want(t, run+"--gpu -d c -- 'nvidia-smi -L; ls /dev | grep -c nvidia'", 0, "GPU 0")
	want(t, run+"-d c -- 'ls /dev | grep -c nvidia; true'", 0, "0\n")
}

// The owner stops one job and changes what is lent: the other job must not notice.
func TestOwner(t *testing.T) {
	m := lend(t, "owner", "podman")
	t.Setenv("SPAREBOX_HOME", m.home)
	hub(t, "mkdir -p own; echo x > own/x")
	start := func(cmd string) string {
		o, _ := hub(t, run+"-d own --detach -- '"+cmd+"' 2>/dev/null")
		id := strings.TrimSpace(o)
		m.until("log", func() bool { o, _ := hub(t, "sparebox logs "+id); return strings.Contains(o, "go") })
		return id
	}
	kept, stopped := start("echo go; sleep 15; echo end"), start("echo go; sleep 300")
	m.do("set", "cpus=2", "memory=512m")
	m.until("new settings", func() bool { o, _ := hub(t, "sparebox status"); return strings.Contains(o, "2 cores, 0.5 GB") })
	for _, j := range worker.ReadStatus().Jobs {
		if _, mb := j.Usage(); j.Cgroup == "" || mb > 256 {
			t.Errorf("usage of %s: %d MB in %q", j.ID, mb, j.Cgroup)
		}
		if j.ID == stopped {
			if err := worker.Stop(j.Ref); err != nil {
				t.Error(err)
			}
		}
	}
	want(t, "sparebox wait "+stopped, 130, "stopped by the owner")
	want(t, "sparebox wait "+kept, 0, "end")
	codes := map[string]int{}
	m.until("history", func() bool {
		for _, p := range worker.History() {
			codes[p.ID] = p.Code
		}
		return len(codes) == 2
	})
	if codes[stopped] != 130 || codes[kept] != 0 {
		t.Error("history:", codes)
	}
}

// A machine frozen like a virtual machine on pause, that belongs to a third party.
func TestSleepingMachine(t *testing.T) {
	m := lend(t, "vm", "podman")
	hub(t, "rm -f woken; mkdir -p w; echo x > w/x")
	want(t, "sparebox machine third-party vm on && sparebox machine wake vm --wait 90s -- 'touch ~/woken; echo key-1234' && sparebox machine wake vm", 0, "not shown")
	freeze := func(s string) {
		if m.cmd == nil {
			return
		}
		sh("pkill", "-"+s, "-P", strconv.Itoa(m.cmd.Process.Pid), "-x", "ssh")
		sh("kill", "-"+s, strconv.Itoa(m.cmd.Process.Pid))
	}
	freeze("STOP")
	defer freeze("CONT")
	m.until("asleep", func() bool { o, _ := hub(t, "sparebox status"); return strings.Contains(o, "asleep, can be woken") })

	want(t, run+"-d w -- true", 75, "belongs to a third party")
	want(t, run+"-d w --on vm -- true", 75, "belongs to a third party")
	want(t, "ls woken", 2)
	thawed := make(chan bool)
	go func() {
		defer close(thawed)
		for range 200 {
			if _, code := hub(t, "ls woken"); code == 0 {
				freeze("CONT")
				return
			}
			time.Sleep(300 * time.Millisecond)
		}
	}()
	o := want(t, run+"-d w --third-party -- echo hello", 0, "vm is asleep: waking it up, for 1m30s at most", "runs on vm", "hello")
	<-thawed
	o += want(t, "touch w/sparebox.third-party; "+run+"-d w -- echo again; sparebox status", 0, "again", "ready", "third party")
	want(t, "sparebox stats --json --on vm", 0, `"runs": 2`, `"wakes": 1`)

	m.stop(syscall.SIGTERM) // as when the computer stops
	want(t, "sparebox machine wake vm --wait 3s -- 'echo key-1234; true'; sparebox status", 0, "asleep, can be woken")
	t0 := time.Now()
	o += want(t, run+"-d w -- true", 75, "vm did not wake up: no sign of it after 3s")
	if d := time.Since(t0); d > 20*time.Second {
		t.Error("slow to give up:", d)
	}
	o += want(t, run+"-d w -- true; sparebox status", 0, "next try in 5 min")
	want(t, `printf '%s\n' '{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"machines","arguments":{}}}' | sparebox mcp`, 0, "asleep, did not wake up", "third party")

	m.start()
	os.WriteFile(filepath.Join(m.home, "worker", "off"), nil, 0o600) // what "worker off" does
	m.stop(syscall.SIGTERM)
	os.Remove(filepath.Join(m.home, "worker", "off"))
	want(t, "rm -f woken; sparebox machine wake vm -- touch woken; "+run+"-d w -- true", 75, "vm is off")
	want(t, "ls woken; pgrep -f '[s]parebox waker'", 1)
	if strings.Contains(o, "key-1234") {
		t.Error("the wake command was shown:", o)
	}
}

func TestDiskTooSmall(t *testing.T) {
	m := lend(t, "tiny", "podman")
	hub(t, "mkdir -p tiny")
	m.do("set", "min-free=900000g")
	m.until("disk", func() bool {
		o, _ := hub(t, "sparebox status")
		return strings.Contains(o, "disk too small for its settings")
	})
	want(t, "! sparebox status | grep 'tiny *ready'", 0) // it takes nothing, so it is not ready
	want(t, run+"-d tiny -- true", 75, "tiny has a disk too small for its settings")
	if o := m.do("status"); !strings.Contains(o, "It will never take a job. Try: sparebox worker set min-free=") {
		t.Error(o)
	}
	c := exec.Command(bin, "worker", "check")
	c.Env = append(os.Environ(), "SPAREBOX_HOME="+m.home)
	if o, err := c.CombinedOutput(); err == nil || !strings.Contains(string(o), "FAILED room on the disk") {
		t.Errorf("%v\n%s", err, o)
	}
	m.do("set", "min-free=2g")
	want(t, "until sparebox status | grep -q 'tiny *ready'; do sleep 1; done; "+run+"-d tiny -- true", 0)
}

// What recent versions of runc do, for computers that have an older one: a bind mount with an option
// it does not know is refused. Podman takes runc when crun is missing.
const strictRunc = `#!/usr/bin/python3 -I
import json, os, sys
known = set("""async atime bind defaults dev diratime dirsync exec iversion lazytime loud mand noatime nodev nodiratime
noexec noiversion nolazytime nomand norelatime nostrictatime nosuid nosymfollow rbind relatime remount ro rw silent
strictatime suid sync symfollow private shared slave unbindable rprivate rshared rslave runbindable""".split())
if "create" in sys.argv:
    if os.path.exists(os.path.dirname(sys.argv[0]) + "/broken"):
        sys.exit("runc: broken on purpose")
    for m in json.load(open(sys.argv[sys.argv.index("--bundle") + 1] + "/config.json"))["mounts"]:
        o = m.get("options", [])
        if {"bind", "rbind"} & set(o) and set(o) - known:
            sys.exit("runc: invalid mount %s: bind mounts cannot have any filesystem-specific options applied" % m["destination"])
os.execvp("runc", ["runc"] + sys.argv[1:])
`

func TestRunc(t *testing.T) {
	if _, err := exec.LookPath("runc"); err != nil {
		t.Skip("runc is missing")
	}
	d := t.TempDir()
	os.WriteFile(d+"/strict", []byte(strictRunc), 0o755)
	os.WriteFile(d+"/containers.conf", []byte("[engine]\nruntime = \"strict\"\n[engine.runtimes]\nstrict = [\""+d+"/strict\"]\n"), 0o644)
	t.Setenv("CONTAINERS_CONF_OVERRIDE", d+"/containers.conf")

	// An image with something in /work: none of it may reach the job.
	const image = "localhost/sparebox-e2e-work"
	c := exec.Command("podman", "build", "-q", "-t", image, "-")
	c.Stdin = strings.NewReader("FROM docker.io/library/debian:trixie-slim\nRUN mkdir -p /work/.deep/er && echo no > /work/.deep/er/trap && chmod 500 /work/.deep\n")
	if o, err := c.CombinedOutput(); err != nil {
		t.Fatalf("%v\n%s", err, o)
	}
	defer sh("podman", "rmi", image)

	m := lend(t, "runc", "podman", "image.work="+image)
	if o := m.do("check"); strings.Contains(o, "FAILED") {
		t.Error(o)
	}
	hub(t, "mkdir -p runc; echo hello > runc/a")
	want(t, run+"-d runc --image work -r b -- 'ls -A; cat a; echo made > b' && cat runc/b", 0, "hello", "made")
	if o, _ := hub(t, run+"-d runc --image work -- 'ls -A'"); strings.Contains(o, ".deep") {
		t.Error("the content of the image came along:", o)
	}

	// Nothing starts any more: the machine must not say that it is ready.
	m.stop(syscall.SIGTERM)
	os.WriteFile(d+"/broken", nil, 0o600)
	c = exec.Command(bin, "worker", "setup", "--hub", "hub@127.0.0.1", "--name", "other", "--engine", "podman")
	other := t.TempDir()
	c.Env = append(os.Environ(), "SPAREBOX_HOME="+other)
	if o, err := c.CombinedOutput(); err == nil || !strings.Contains(string(o), "nothing was set up") || !strings.Contains(string(o), `"crun"`) {
		t.Errorf("%v\n%s", err, o)
	}
	if f, _ := filepath.Glob(other + "/*"); len(f) != 0 {
		t.Error("written:", f)
	}
	m.launch()
	m.until("broken", func() bool { o, _ := hub(t, "sparebox status"); return strings.Contains(o, "cannot start a box") })
	want(t, "! sparebox status | grep 'runc *ready'; "+run+"-d runc -- true", 75, "runc cannot start a box")
	if o := m.do("status"); !strings.Contains(o, "broken on purpose") || !strings.Contains(o, `"crun"`) {
		t.Error(o)
	}
	os.Remove(d + "/broken") // repaired: it comes back by itself
	want(t, "until sparebox status | grep -q 'runc *ready'; do sleep 1; done; "+run+"-d runc -- true", 0)
}

// A virtual machine is frozen just before a job comes, and its connection dies without a word.
func TestFrozenWithAnOffer(t *testing.T) {
	m := lend(t, "ice", "podman")
	hub(t, "rm -f woken; mkdir -p ice; echo x > ice/x")
	want(t, "sparebox machine wake ice --wait 60s -- touch woken", 0)
	pid := strconv.Itoa(m.cmd.Process.Pid)
	sh("pkill", "-STOP", "-P", pid, "-x", "ssh") // for good: this connection never says anything again
	sh("kill", "-STOP", pid)
	defer sh("kill", "-CONT", pid)
	back := make(chan time.Time, 1)
	go func() {
		for range 300 {
			if _, code := hub(t, "ls woken"); code == 0 {
				back <- time.Now()
				sh("kill", "-CONT", pid)
				return
			}
			time.Sleep(200 * time.Millisecond)
		}
		back <- time.Now()
	}()
	o := want(t, run+"-d ice -- echo done once", 0, "runs on ice", "done once")
	if d := time.Since(<-back); d > 15*time.Second {
		t.Error("slow to start after the machine came back:", d)
	}
	if strings.Contains(o, "is full") {
		t.Error("nothing runs there:", o)
	}
	time.Sleep(3 * time.Second)
	if n := strings.Count(m.log.String(), " started"); n != 1 {
		t.Errorf("started %d times", n)
	}
}

// What the owner chose for every job, what each job says, and projects that must stay at home.
func TestDefaults(t *testing.T) {
	const image = "localhost/sparebox-e2e-kit"
	c := exec.Command("podman", "build", "-q", "-t", image, "-")
	c.Stdin = strings.NewReader("FROM docker.io/library/debian:trixie-slim\nRUN echo yes > /kit\n")
	if o, err := c.CombinedOutput(); err != nil {
		t.Fatalf("%v\n%s", err, o)
	}
	defer sh("podman", "rmi", image)
	guest := lend(t, "guest", "podman", "image.kit="+image)
	hub(t, "mkdir -p p/sub; echo x > p/sub/x; sparebox machine third-party guest on")
	defer hub(t, "rm -f .sparebox/hub/defaults.json")

	want(t, "sparebox run -d p -- true", 75, "third party") // nothing allows it yet
	want(t, "sparebox defaults image=kit cpus=0.5 memory=256m third-party=on retry=on && stat -c %a .sparebox/hub/defaults.json", 0, "image=kit", "\n600")
	want(t, "sparebox defaults cpus=1000000; sparebox defaults", 0, "cpus=0.5")

	const look = " -- 'cat /kit; cat /sys/fs/cgroup/memory.max'"
	want(t, "sparebox run -d p"+look, 0, "yes\n", "268435456")
	want(t, "sparebox run -d p -m 300m"+look, 0, "yes\n", "314572800")
	for _, s := range []string{"sparebox run --image none -d p", "sparebox run --tools none -d p", "touch p/sparebox.tools; sparebox run -d p"} {
		if o, _ := hub(t, s+look); strings.Contains(o, "yes") || !strings.Contains(o, "268435456") {
			t.Errorf("%s: %s", s, o)
		}
	}
	hub(t, "rm p/sparebox.tools")
	call := `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"run","arguments":{"dir":"/home/hub/p","command":"cat /kit"%s}}}`
	want(t, "(echo '"+fmt.Sprintf(call, "")+"'; sleep 10) | sparebox mcp", 0, "yes")

	// The same machine, when each project has to allow it: the defaults are not enough any more.
	want(t, "sparebox machine third-party guest ask && sparebox status && sparebox run -d p -- true", 75, "each project has to allow it", "allowed for each project")
	want(t, "touch p/sparebox.third-party && sparebox run -d p -- echo allowed; rm p/sparebox.third-party; sparebox machine third-party guest on", 0, "runs on guest", "allowed")

	// The only machine belongs to a third party: a private project goes nowhere.
	const no = "guest belongs to a third party"
	want(t, "sparebox run --private --third-party -d p -- true", 75, no)
	want(t, "sparebox run --third-party=false -d p -- true", 75, no)
	want(t, "echo '"+fmt.Sprintf(call, `,"private":true,"third_party":true`)+"' | sparebox mcp", 0, no)
	want(t, "touch p/sparebox.private p/sparebox.third-party; sparebox run --third-party -d p -- true", 75, no)
	want(t, "sparebox run --third-party -d p/sub -- true", 75, no)
	want(t, "mkdir q; cp -r p q/; sparebox run --third-party -d q -- true", 75, no)
	if o, _ := hub(t, "ls .sparebox/hub/jobs"); strings.TrimSpace(o) != "" {
		t.Error("left in the queue:", o)
	}
	home := lend(t, "home", "podman", "image.kit="+image)
	want(t, "sparebox run --third-party -d p -- true", 0, "runs on home")

	// A machine that restarts is waited for.
	home.stop(syscall.SIGTERM)
	go func() { time.Sleep(4 * time.Second); home.launch() }()
	want(t, "sparebox run -d p -- echo back", 0, "runs on home", "back")
	guest.do("status")
}

// The figures come from the kernel of the machine, for each engine.
func TestStats(t *testing.T) {
	for _, e := range []string{"podman", "docker"} {
		t.Run(e, func(t *testing.T) {
			name := "count-" + e
			lend(t, name, e)
			hub(t, "mkdir "+name+"; head -c 300000 /dev/urandom > "+name+"/in")
			run := "sparebox run -d " + name + " -c 1 -m 512m "
			// 6 s of one full core, then 200 MB of memory, and 100 KB of results, which leave again with the folder.
			want(t, run+`-r out -- 'timeout 6 sh -c "while :; do :; done"; head -c 200m /dev/zero | tail -c 200m | wc -c; head -c 100000 in > out'`, 0, "209715200")
			want(t, run+"-- 'exit 3'", 3)
			want(t, run+"-t 1 -- 'sleep 90'", 124)
			o, code := hub(t, "sparebox stats --json --on "+name)
			var st struct {
				Total struct {
					Runs, Succeeded, Failed int
					CPU                     *float64 `json:"cpu_seconds"`
					Percent                 *float64 `json:"cpu_percent"`
					Peak                    *int64   `json:"memory_peak_mb"`
					Sent                    *int64   `json:"sent_bytes"`
					Received                *int64   `json:"received_bytes"`
					Wakes                   *int
					Measured                struct{ CPU, Memory, Data int }
				}
			}
			if err := json.Unmarshal([]byte(o), &st); err != nil || code != 0 {
				t.Fatal(code, err, o)
			}
			u := st.Total
			if u.Runs != 3 || u.Succeeded != 1 || u.Failed != 2 || u.Measured.CPU != 3 || u.Measured.Memory != 3 || u.Measured.Data != 3 {
				t.Fatal(o)
			}
			if *u.CPU < 5 || *u.CPU > 12 || *u.Percent < 5 || *u.Percent > 25 || *u.Peak < 200 || *u.Peak > 512 {
				t.Error("processor or memory:", o)
			}
			if *u.Sent < 1100000 || *u.Sent > 1200000 || *u.Received < 100000 || *u.Received > 130000 || *u.Wakes != 0 {
				t.Error("data or wake-ups:", o)
			}
			want(t, "sparebox stats", 0, name, "3: 1 succeeded (33%), 2 failed", "of the cores given to the runs")
			want(t, "cat .sparebox/hub/runs.jsonl | grep -c urandom", 1, "0")

			// Labels: the option, the file, a wrong file, and a wrong option, which sends nothing.
			small := "sparebox run -d " + name + " -c 0.5 -m 256m "
			want(t, small+"--label montage -- true", 0)
			want(t, "echo controle > "+name+"/sparebox.label; "+small+"--split 2 -- true", 0)
			want(t, "echo Not One > "+name+"/sparebox.label; "+small+"-- true", 0, "no label: sparebox.label was left aside")
			want(t, small+"--label 'Not One' -- echo ran", 1, "24 characters")
			o, _ = hub(t, "sparebox stats --json --on "+name)
			var by struct {
				Labels []struct {
					Name     *string
					Runs     int
					Machines []struct{ Name string }
				}
			}
			if err := json.Unmarshal([]byte(o), &by); err != nil {
				t.Fatal(err, o)
			}
			got := map[string]int{}
			for _, l := range by.Labels {
				n := "none"
				if l.Name != nil {
					n = *l.Name
				}
				if got[n] = l.Runs; len(l.Machines) != 1 || l.Machines[0].Name != name {
					t.Error("machines of", n, o)
				}
			}
			if len(got) != 3 || got["montage"] != 1 || got["controle"] != 2 || got["none"] != 4 {
				t.Error(got, o)
			}
		})
	}
}
