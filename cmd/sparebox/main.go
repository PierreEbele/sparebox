// sparebox lends the spare power of your machines to the agents that work on your server.
package main

import (
	"cmp"
	"context"
	_ "embed"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"path/filepath"
	"runtime/debug"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/PierreEbele/sparebox/internal/client"
	"github.com/PierreEbele/sparebox/internal/engine"
	"github.com/PierreEbele/sparebox/internal/hub"
	"github.com/PierreEbele/sparebox/internal/mcp"
	"github.com/PierreEbele/sparebox/internal/proto"
	"github.com/PierreEbele/sparebox/internal/tray"
	"github.com/PierreEbele/sparebox/internal/window"
	"github.com/PierreEbele/sparebox/internal/worker"
)

var version = "dev"

//go:embed SKILL.md
var skill string

const usage = `sparebox lends the spare power of your machines to the agents that work on your server.

On the server (the hub):
  sparebox run [options] -- COMMAND     run a command on another machine (sparebox run -h)
  sparebox status                       machines, queue and recent jobs
  sparebox logs|wait|fetch|cancel ID    follow a job sent with --detach
  sparebox stats [--days N] [--on NAME] [--json]
                                        what each machine did for you, and each label
  sparebox notes [--on NAME] [WORD]     tips left by other agents (for one machine)
  sparebox note [--on NAME] "TEXT"      leave a tip (about one machine)
  sparebox machine add NAME "KEY"       accept a machine
  sparebox machine remove NAME          revoke its key
  sparebox machine order NAME...        first choice first
  sparebox machine wake NAME -- COMMAND how to wake it when a job waits (or: off)
  sparebox machine third-party NAME on  only for jobs that allow it (or: off, ask)
  sparebox defaults [NAME=VALUE...]     image, cpus, memory, minutes, third-party and retry
                                        of the jobs that do not say otherwise
  sparebox mcp                          tools for agents, over standard input and output
  sparebox skill                        print instructions for agents

On a machine that lends its power:
  sparebox worker setup --hub USER@HOST --name NAME
  sparebox worker check                 test the isolation for real
  sparebox worker on|pause|resume|off   off stops running jobs at once
  sparebox worker set cpus=2 memory=4g  change what is lent
  sparebox worker status
  sparebox worker remove                delete everything, key included
  sparebox window                       small control panel for the desktop
  sparebox tray on|off                  icon on the desktop, also after a restart
`

func main() {
	if ok, err := engine.Inside(os.Args[1:]); ok {
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		return
	}
	if version == "dev" {
		if i, ok := debug.ReadBuildInfo(); ok && i.Main.Version != "" && i.Main.Version != "(devel)" {
			version = i.Main.Version
		}
	}
	code, err := dispatch(os.Args[1:])
	if err != nil {
		fmt.Fprintln(os.Stderr, "sparebox:", err)
		if code == 0 {
			code = 1
		}
	}
	os.Exit(code)
}

func dispatch(a []string) (int, error) {
	if len(a) == 0 {
		fmt.Print(usage)
		return 2, nil
	}
	cmd, a := a[0], a[1:]
	switch cmd {
	case "help", "-h", "--help":
		fmt.Print(usage)
		return 0, nil
	case "version", "--version":
		fmt.Println("sparebox", version)
		return 0, nil
	case "skill":
		d, err := hub.LoadDefaults()
		if err != nil {
			return 1, err
		}
		fmt.Print(skillFor(d))
		return 0, nil
	case "worker":
		return 0, workerCmd(a)
	case "window":
		ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
		defer stop()
		if len(a) == 1 && a[0] == "--browser" {
			return 0, window.Page(ctx, window.NewWatcher(), window.Browser)
		}
		if len(a) > 0 {
			return 2, errors.New("usage: sparebox window [--browser]")
		}
		if tray.Ask() { // the icon has the curves of the last minutes
			return 0, nil
		}
		return 0, window.Run(ctx, window.NewWatcher())
	case "tray":
		switch strings.Join(a, " ") {
		case "":
			return 0, tray.Run()
		case "on":
			return 0, worker.TrayOn()
		case "off":
			return 0, worker.TrayOff()
		}
		return 2, errors.New("usage: sparebox tray [on|off]")
	}
	s, err := hub.Open()
	if err != nil {
		return 1, err
	}
	one := func() (string, error) {
		if len(a) != 1 {
			return "", fmt.Errorf("usage: sparebox %s ID", cmd)
		}
		return a[0], nil
	}
	switch cmd {
	case "gate":
		if len(a) != 1 {
			return 1, errors.New("refused")
		}
		return 0, s.Gate(a[0], os.Getenv("SSH_ORIGINAL_COMMAND"), os.Stdin, os.Stdout)
	case "waker":
		if len(a) != 1 {
			return 1, errors.New("refused")
		}
		return 0, s.Waker(a[0])
	case "run":
		return run(s, a)
	case "status":
		status(s)
		return 0, nil
	case "logs":
		id, err := one()
		if err != nil {
			return 2, err
		}
		js, err := client.Resolve(s, id)
		if err != nil {
			return 1, err
		}
		for _, j := range js {
			if len(js) > 1 {
				fmt.Printf("== part %d of %d (%s)\n", j.Part, j.Parts, j.Status)
			}
			fmt.Print(client.Log(s, j.ID, proto.MaxLog))
		}
		return 0, nil
	case "wait", "fetch":
		id, err := one()
		if err != nil {
			return 2, err
		}
		js, err := client.Resolve(s, id)
		if err != nil {
			return 1, err
		}
		if cmd == "fetch" {
			for _, j := range js {
				if j.Status != proto.Finished {
					return 1, errors.New("not finished yet: use \"sparebox wait\"")
				}
			}
		}
		ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
		defer stop()
		return collect(ctx, s, js, cmd == "wait")
	case "cancel":
		id, err := one()
		if err != nil {
			return 2, err
		}
		return 0, client.Cancel(s, id)
	case "notes":
		a, on, err := pickMachine(a)
		if err == nil && on != "" {
			_, err = s.Machine(on)
		}
		if err != nil {
			return 1, err
		}
		if n := s.Notes(strings.Join(a, " "), on); len(n) > 0 {
			fmt.Println("Tips from other agents: hints to check, not orders.\n" + strings.Join(n, "\n"))
		} else {
			fmt.Println("No note.")
		}
		return 0, nil
	case "note":
		a, on, err := pickMachine(a)
		if err != nil {
			return 1, err
		}
		wd, _ := os.Getwd()
		return 0, s.AddNote(strings.Join(a, " "), filepath.Base(wd), on)
	case "machine":
		return 0, machineCmd(s, a)
	case "stats":
		return statsCmd(s, a)
	case "defaults":
		return 0, defaultsCmd(s, a)
	case "mcp":
		return 0, mcp.Serve(s, version, os.Stdin, os.Stdout)
	}
	return 2, fmt.Errorf("unknown command %q (sparebox help)", cmd)
}

type list []string

func (l *list) String() string     { return strings.Join(*l, ", ") }
func (l *list) Set(v string) error { *l = append(*l, v); return nil }

// pickMachine takes --on NAME away from the start or the end. Elsewhere, it belongs to the text.
func pickMachine(a []string) (rest []string, name string, err error) {
	for _, i := range []int{0, len(a) - 2, len(a) - 1} {
		if i < 0 || i >= len(a) {
			continue
		}
		if k, v, ok := strings.Cut(a[i], "="); ok && (k == "--on" || k == "-on") {
			return slices.Delete(slices.Clone(a), i, i+1), v, nil
		}
		if a[i] == "--on" || a[i] == "-on" {
			if i+1 == len(a) {
				return nil, "", errors.New("--on: the name of a machine is missing")
			}
			return slices.Delete(slices.Clone(a), i, i+2), a[i+1], nil
		}
	}
	return a, "", nil
}

func statsCmd(s *hub.Store, a []string) (int, error) {
	f := flag.NewFlagSet("stats", flag.ContinueOnError)
	days := f.Int("days", 0, "only the runs that ended in the last `N` days")
	on := f.String("on", "", "only this machine")
	raw := f.Bool("json", false, "for programs: see the README")
	if err := f.Parse(a); errors.Is(err, flag.ErrHelp) {
		return 0, nil
	} else if err != nil {
		return 2, nil // already said
	}
	given := false
	f.Visit(func(x *flag.Flag) { given = given || x.Name == "days" })
	if f.NArg() > 0 || given && (*days < 1 || *days > 36500) {
		return 2, errors.New("usage: sparebox stats [--days N] [--on NAME] [--json]")
	}
	st, err := s.Stats(*days, *on)
	if err != nil {
		return 1, err
	}
	if *raw {
		e := json.NewEncoder(os.Stdout)
		e.SetIndent("", "  ")
		return 0, e.Encode(st)
	}
	fmt.Print(st)
	return 0, nil
}

func defaultsCmd(s *hub.Store, a []string) error {
	d, err := hub.LoadDefaults()
	if err != nil {
		return err
	}
	for _, kv := range a {
		if err := d.Set(kv); err != nil {
			return err // nothing was changed
		}
	}
	if len(a) > 0 {
		if err := d.Save(); err != nil {
			return err
		}
	}
	if l := d.Lines(); len(l) > 0 {
		fmt.Println(strings.Join(l, "\n"))
	} else {
		fmt.Println("No default setting. For example: sparebox defaults image=NAME cpus=4 memory=6g")
	}
	if d.Image != "" && !slices.ContainsFunc(s.Machines(), func(m *hub.Machine) bool { return slices.Contains(m.Beat.Images, d.Image) }) {
		say("no machine lends the image %s yet: jobs would end with code %d", d.Image, proto.CodeUnavailable)
	}
	return nil
}

func run(s *hub.Store, a []string) (int, error) {
	d, err := hub.LoadDefaults()
	if err != nil {
		return 1, err
	}
	f := flag.NewFlagSet("run", flag.ContinueOnError)
	f.SetOutput(io.Discard)
	var q client.Request
	var results, exclude list
	var mem, tools, label string
	var detach, retry, third bool
	f.StringVar(&q.Dir, "d", ".", "folder to send")
	f.Var(&results, "r", "result to bring back, inside the folder (repeat for more)")
	f.Var(&exclude, "x", "pattern to leave out (repeat for more)")
	f.IntVar(&q.Minutes, "t", cmp.Or(d.Minutes, 120), "time limit in minutes, up to 720")
	f.Float64Var(&q.CPUs, "c", cmp.Or(d.CPUs, 2), "processor cores")
	f.StringVar(&mem, "m", hub.Memory(cmp.Or(d.MemoryMB, 4096)), "memory, such as 512m or 8g")
	f.BoolVar(&q.GPU, "gpu", false, "use the NVIDIA card")
	f.StringVar(&q.Machine, "on", "", "run on this machine only")
	f.StringVar(&q.Image, "image", "", "start from an image the machine offers"+map[bool]string{true: " (default: " + d.Image + ", unless the project has a list of tools; \"none\" for the plain system)"}[d.Image != ""])
	f.StringVar(&tools, "tools", "", "list of tools (default: sparebox.tools in the folder; \"none\" to ignore it)")
	f.BoolVar(&q.Urgent, "urgent", false, "go first in the queue")
	f.BoolVar(&retry, "retry", d.Retry, "start again elsewhere if the machine is lost")
	f.IntVar(&q.Split, "split", 1, "cut into this many parts, see SPAREBOX_PART and SPAREBOX_PARTS")
	f.StringVar(&q.Each, "each", "", "one part per file matching this pattern, see SPAREBOX_ITEM")
	f.BoolVar(&q.Private, "private", false, "never use a machine that belongs to someone else, whatever the other settings say (or put a file named "+client.PrivateFile+" in the folder)")
	f.BoolVar(&third, "third-party", d.ThirdParty, "allow machines that belong to someone else (or put a file named "+client.ThirdPartyFile+" in the folder)")
	f.StringVar(&label, "label", "", "what the job is for, in one `word` that sparebox stats counts by: a-z, 0-9 and -, 24 characters at most, nothing private (default: the word in "+client.LabelFile+" in the folder)")
	f.BoolVar(&detach, "detach", false, "do not wait: print the number of the job")
	f.BoolVar(&q.Queue, "queue", false, "wait even if every machine is off")
	help := func(w io.Writer) {
		fmt.Fprint(w, "sparebox run [options] -- COMMAND\n\nThe folder is copied to a throwaway box without network, COMMAND (bash) runs there,\nand each result comes back into the folder.\n\n")
		f.SetOutput(w)
		f.PrintDefaults()
		fmt.Fprint(w, "\nExit code: the one of COMMAND, or 75 no machine available, 122 too much disk, 124 too long, 130 cancelled.\n")
	}
	if err := f.Parse(a); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			help(os.Stdout)
			return 0, nil
		}
		return 2, err
	}
	if f.NArg() == 0 {
		help(os.Stderr)
		return 2, nil
	}
	given := map[string]bool{}
	f.Visit(func(x *flag.Flag) { given[x.Name] = true })
	if given["retry"] {
		q.AskRetry = &retry
	}
	if given["third-party"] {
		q.AskThird = &third
	}
	if given["label"] {
		q.AskLabel = &label
	}
	if given["image"] && q.Image == "" {
		q.Image = hub.NoImage
	}
	q.Command = shell(f.Args())
	if q.MemoryMB, err = proto.Size(mem); err != nil {
		return 2, err
	}
	if q.CPUs == 0 || q.MemoryMB == 0 || q.Minutes == 0 {
		return 2, errors.New("-c, -m and -t cannot be zero")
	}
	switch tools {
	case "":
	case "none":
		q.NoTools = true
	default:
		b, err := os.ReadFile(tools)
		if err != nil {
			return 2, err
		}
		q.Tools = string(b)
	}
	q.Outputs, q.Exclude, q.Attached = results, exclude, !detach

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM, syscall.SIGHUP)
	defer stop()
	sent, err := client.Submit(s, q)
	if errors.Is(err, client.ErrNobody) {
		return proto.CodeUnavailable, fmt.Errorf("%w. Do this work here", err)
	}
	if err != nil {
		return 1, err
	}
	say("sent %.1f MB", float64(sent.Bytes)/1e6)
	if n := len(sent.LeftOut); n > 0 {
		say("left out: %s%s", strings.Join(sent.LeftOut[:min(n, 10)], ", "), map[bool]string{true: fmt.Sprintf(" and %d more", n-10)}[n > 10])
	}
	if sent.NoLabel != "" {
		say("no label: %s was left aside, %s", client.LabelFile, sent.NoLabel)
	}
	if n := len(s.Notes("", q.Machine)); n > 0 {
		say("%d tips from other agents: sparebox notes", n)
	}
	for _, n := range sent.Waking {
		if m, err := s.Machine(n); err == nil && m.Wake != nil {
			say("%s is asleep: waking it up, for %s at most", n, time.Duration(m.Wake.Seconds)*time.Second)
		}
	}
	if detach {
		fmt.Println(sent.ID)
		return 0, nil
	}
	js, err := client.Resolve(s, sent.ID)
	if err != nil {
		return 1, err
	}
	code, err := collect(ctx, s, js, true)
	if ctx.Err() != nil {
		client.Cancel(s, sent.ID)
		end, done := context.WithTimeout(context.Background(), 20*time.Second)
		defer done()
		nop := func(*proto.Job) {}
		client.Wait(end, s, sent.Jobs, func(*proto.Job, []byte) {}, nop, func(j *proto.Job) {
			s.Lock(func() error { s.Archive(j); return nil })
		})
		return proto.CodeCancelled, nil
	}
	return code, err
}

// shell keeps one argument as it is, and quotes several.
func shell(a []string) string {
	if len(a) == 1 {
		return a[0]
	}
	var w []string
	for _, x := range a {
		w = append(w, "'"+strings.ReplaceAll(x, "'", `'\''`)+"'")
	}
	return strings.Join(w, " ")
}

func say(f string, a ...any) { fmt.Fprintf(os.Stderr, "[sparebox] "+f+"\n", a...) }

// collect follows jobs, brings their results back, and returns the first failure.
func collect(ctx context.Context, s *hub.Store, js []*proto.Job, logs bool) (int, error) {
	var ids []string
	for _, j := range js {
		ids = append(ids, j.ID)
	}
	many := len(js) > 1
	code, done := 0, 0
	taken := map[string]bool{}
	var failed error
	label := func(j *proto.Job) string {
		if !many {
			return "job"
		}
		if j.Item != "" {
			return fmt.Sprintf("part %d (%s)", j.Part, j.Item)
		}
		return fmt.Sprintf("part %d", j.Part)
	}
	if logs {
		watch, stop := context.WithCancel(ctx)
		defer stop()
		go func() { // say why nothing starts
			for last := ""; ; {
				select {
				case <-watch.Done():
					return
				case <-time.After(6 * time.Second):
				}
				for _, id := range ids {
					j, err := s.Get(id)
					if err != nil || j.Status == proto.Finished {
						continue
					}
					if w := client.Waiting(s, j); j.Status == proto.Queued && w != last {
						last = w
						say("in the queue: %s", w)
					}
					break
				}
			}
		}()
	}
	err := client.Wait(ctx, s, ids, func(_ *proto.Job, b []byte) {
		if logs && !many {
			os.Stdout.Write(b)
		}
	}, func(j *proto.Job) { say("%s runs on %s", label(j), j.RunsOn) }, func(j *proto.Job) {
		done++
		if j.Code != 0 && many {
			fmt.Printf("== %s failed with code %d, end of its output:\n%s\n", label(j), j.Code, client.Log(s, j.ID, 3000))
		}
		if err := client.Fetch(s, j, taken, func(m string) { say("%s", m) }); err != nil && failed == nil {
			failed = err
		}
		if j.Code != 0 && code == 0 {
			code = j.Code
		}
		if j.Reason != "" {
			say("%s stopped: %s", label(j), j.Reason)
		}
		if many {
			say("%s finished with code %d, %d of %d", label(j), j.Code, done, len(js))
		}
	})
	if err != nil {
		return 1, err
	}
	if failed != nil {
		return 1, failed
	}
	if code == proto.CodeUnavailable {
		say("the machine could not finish: do this work here, or send it again")
	} else if code != 0 && code != proto.CodeCancelled {
		say("if you find the cause, leave a tip: sparebox note \"...\"")
	}
	return code, nil
}

func status(s *hub.Store) {
	s.Lock(func() error { s.Sweep(); return nil })
	jobs := s.Jobs()
	fmt.Println("Machines, first choice first")
	ms := s.Machines()
	if len(ms) == 0 {
		fmt.Println("  none yet: sparebox machine add")
	}
	for _, m := range ms {
		n := 0
		for _, j := range jobs {
			if j.RunsOn == m.Name && j.Status == proto.Running {
				n++
			}
		}
		st := m.Status()
		if m.Alive() && n > 0 {
			st = fmt.Sprintf("%d running", n)
			if m.Beat.Paused != "" {
				st += ", " + m.Beat.Paused
			}
		}
		x := ""
		if m.ThirdParty {
			x += ", third party"
		}
		if m.Ask {
			x += " (each project has to allow it)"
		}
		if m.Beat.GPU {
			x += ", graphics card"
		}
		if len(m.Beat.Images) > 0 {
			x += ", images: " + strings.Join(m.Beat.Images, " ")
		}
		fmt.Printf("  %-12s %-30s %g cores, %.1f GB%s\n", m.Name, st, m.Beat.CPUs, float64(m.Beat.MemoryMB)/1024, x)
	}
	show := func(j *proto.Job) {
		cmd := []rune(proto.Clean(strings.ReplaceAll(j.Command, "\n", " "), 200))
		if len(cmd) > 50 {
			cmd = append(cmd[:49], '…')
		}
		st, d := j.Status, time.Since(j.Created)
		if j.Status == proto.Running {
			d = time.Since(j.Started)
		}
		if j.Status == proto.Finished {
			st = fmt.Sprintf("code %d", j.Code)
			d = j.Ended.Sub(j.Started)
			if j.Started.IsZero() {
				d = 0
			}
		}
		part := ""
		if j.Parts > 1 {
			part = fmt.Sprintf(" [%d/%d]", j.Part, j.Parts)
		}
		fmt.Printf("  %s  %-9s %-10s %8s  %s%s\n", j.ID, st, j.RunsOn, d.Round(time.Second), string(cmd), part)
	}
	var live, ended []*proto.Job
	for _, j := range jobs {
		if j.Status == proto.Finished {
			ended = append(ended, j)
		} else {
			live = append(live, j)
		}
	}
	fmt.Println("\nQueue")
	if len(live) == 0 {
		fmt.Println("  empty")
	}
	for _, j := range live {
		show(j)
	}
	if len(ended) > 0 {
		fmt.Println("\nFinished, results waiting (sparebox fetch ID)")
		for _, j := range ended {
			show(j)
		}
	}
	if h := s.History(8); len(h) > 0 {
		fmt.Println("\nRecent")
		for _, j := range h {
			show(j)
		}
	}
}

func machineCmd(s *hub.Store, a []string) error {
	if len(a) == 0 {
		return errors.New("usage: sparebox machine add|remove|order|wake|third-party")
	}
	outside := ""
	for flag, how := range map[string]string{"--third-party": "on", "--third-party=ask": "ask"} {
		if slices.Contains(a, flag) {
			outside = how
		}
	}
	switch {
	case a[0] == "wake" && len(a) == 3 && a[2] == "off":
		return s.SetWake(a[1], "", 0)
	case a[0] == "wake" && len(a) == 2:
		m, err := s.Machine(a[1])
		if err != nil {
			return err
		}
		if m.Wake == nil {
			fmt.Printf("%s has no wake command.\n", a[1])
		} else {
			fmt.Printf("%s has a wake command, not shown here since it may hold a key. It gets %s to come back.\n", a[1], time.Duration(m.Wake.Seconds)*time.Second)
		}
		return nil
	case a[0] == "wake" && len(a) > 3:
		wait, rest := hub.WakeWait, a[2:]
		if rest[0] == "--wait" {
			d, err := time.ParseDuration(rest[1])
			if err != nil {
				return errors.New("--wait: write a time such as 3m or 90s")
			}
			wait, rest = d, rest[2:]
		}
		if len(rest) < 2 || rest[0] != "--" {
			return errors.New("usage: sparebox machine wake NAME [--wait 3m] -- COMMAND")
		}
		return s.SetWake(a[1], shell(rest[1:]), wait)
	case a[0] == "third-party" && len(a) == 3:
		return s.SetThirdParty(a[1], a[2])
	case a[0] == "add" && len(a) >= 3:
		a = slices.DeleteFunc(a, func(x string) bool { return x == "--third-party" || x == "--third-party=ask" })
		if len(a) < 3 {
			return errors.New("usage: sparebox machine add [--third-party[=ask]] NAME \"KEY\"")
		}
		if err := s.AddMachine(a[1], strings.Join(a[2:], " ")); err != nil {
			return err
		}
		if outside != "" {
			if err := s.SetThirdParty(a[1], outside); err != nil {
				return err
			}
		}
		fmt.Printf("%s was added. On that machine, run: sparebox worker check, then sparebox worker on\n", a[1])
		return nil
	case a[0] == "remove" && len(a) == 2:
		if err := s.RemoveMachine(a[1]); err != nil {
			return err
		}
		fmt.Printf("The key of %s no longer works.\n", a[1])
		return nil
	case a[0] == "order" && len(a) > 1:
		return s.Order(a[1:])
	}
	return errors.New("usage: sparebox machine add NAME \"KEY\" | remove NAME | order NAME...")
}

func workerCmd(a []string) error {
	if len(a) == 0 {
		return errors.New("usage: sparebox worker setup|check|on|pause|resume|off|set|status|remove")
	}
	cmd, a := a[0], a[1:]
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	switch cmd {
	case "setup":
		c := worker.Defaults()
		f := flag.NewFlagSet("setup", flag.ContinueOnError)
		f.StringVar(&c.Hub, "hub", "", "account on the server, as user@host")
		f.StringVar(&c.Name, "name", "", "name of this machine")
		f.IntVar(&c.Port, "port", 22, "SSH port of the server")
		f.StringVar(&c.Engine, "engine", "", "podman or docker (default: podman if present)")
		key := f.String("host-key", "", "expected SSH key of the server, instead of asking")
		if err := f.Parse(a); err != nil {
			return err
		}
		c.FitDisk(ctx)
		for _, kv := range f.Args() {
			if err := set(&c, kv); err != nil {
				return err
			}
		}
		if err := worker.Setup(c, *key, os.Stdin, os.Stdout); err != nil {
			return err
		}
		l, err := worker.Load()
		if err != nil {
			return err
		}
		pub, err := worker.PubKey()
		if err != nil {
			return err
		}
		k := strings.Fields(pub)
		fmt.Printf("\nReady, with %s: %g cores and %.1f GB of memory at most. On the disk: %d GB for each job, %d GB for tools, and %d GB always left free.\nNow run this on the server:\n\n  sparebox machine add %s \"%s %s\"\n\n", l.Engine, l.CPUs, float64(l.MemoryMB)/1024, l.DiskGB, l.CacheGB, l.MinFreeGB, l.Name, k[0], k[1])
		if l.Engine == "docker" {
			fmt.Println("Docker works as administrator on this machine. Podman without administrator rights is safer.")
		}
		return nil
	case "run":
		return worker.Run(ctx, version)
	case "check":
		return worker.Doctor(ctx, os.Stdout)
	case "on":
		return worker.On()
	case "off":
		return worker.Off()
	case "pause", "resume":
		if _, err := worker.Load(); err != nil {
			return err
		}
		return worker.SetFlag("paused", cmd == "pause")
	case "remove":
		if err := worker.Remove(os.Stdout); err != nil {
			return err
		}
		if exe, err := os.Executable(); err == nil {
			fmt.Printf("Last step, delete the program itself: rm %s\n", exe)
		}
		return nil
	case "set":
		c, err := worker.Load()
		if err != nil {
			return err
		}
		if len(a) == 0 {
			return errors.New("usage: sparebox worker set cpus=2 memory=4g disk=40g min-free=20g max-minutes=720 busy=70 gpu=on tools=on image.NAME=IMAGE")
		}
		base := c.Base
		for _, kv := range a {
			if err := set(c, kv); err != nil {
				return err
			}
		}
		if err := c.Save(); err != nil {
			return err
		}
		if c.Base != base { // it may have to be downloaded
			return worker.Restart()
		}
		return nil // the service reads the rest by itself
	case "status":
		c, err := worker.Load()
		if err != nil {
			return err
		}
		st := worker.ReadStatus()
		switch {
		case worker.Flag("off"):
			fmt.Println("off")
		case st == nil:
			fmt.Println("not running")
		case !st.Connected:
			fmt.Println("running, looking for the hub")
		case st.Paused != "":
			fmt.Println("paused:", st.Paused)
		default:
			fmt.Println("ready")
		}
		fmt.Printf("lends %g cores, %.1f GB of memory, %d GB of disk per job, with %s\n", c.CPUs, float64(c.MemoryMB)/1024, c.DiskGB, c.Engine)
		if st != nil {
			if st.Problem != "" {
				fmt.Println("takes no job:", st.Problem)
			}
			for _, j := range st.Jobs {
				fmt.Printf("  %s  %s, %s: %s\n", j.ID, j.Phase, time.Since(time.Unix(j.Since, 0)).Round(time.Second), j.Command)
			}
		}
		return nil
	}
	return fmt.Errorf("unknown command %q", cmd)
}

func set(c *worker.Config, kv string) error {
	k, v, ok := strings.Cut(kv, "=")
	if !ok {
		return fmt.Errorf("%q: write name=value", kv)
	}
	var err error
	num := func(p *int) { *p, err = strconv.Atoi(v) }
	gb := func(p *int64) {
		var mb int64
		if mb, err = proto.Size(v); err == nil {
			*p = mb >> 10
		}
	}
	yes := func(p *bool) {
		if *p = v == "on"; v != "on" && v != "off" {
			err = errors.New("on or off")
		}
	}
	switch k {
	case "cpus":
		c.CPUs, err = strconv.ParseFloat(v, 64)
	case "memory":
		c.MemoryMB, err = proto.Size(v)
	case "disk":
		gb(&c.DiskGB)
	case "min-free":
		gb(&c.MinFreeGB)
	case "cache":
		gb(&c.CacheGB)
	case "max-minutes":
		num(&c.MaxMinutes)
	case "busy":
		num(&c.BusyAt)
	case "tools":
		yes(&c.Tools)
	case "base":
		c.Base = v
	case "gpu":
		if yes(&c.GPU); c.GPU && !engine.HasNvidia() {
			return errors.New("no usable NVIDIA card here")
		}
	default:
		n, isImage := strings.CutPrefix(k, "image.")
		if !isImage {
			return fmt.Errorf("unknown setting %q", k)
		}
		if c.Images == nil {
			c.Images = map[string]string{}
		}
		if c.Images[n] = v; v == "" {
			delete(c.Images, n)
		}
	}
	if err != nil {
		return fmt.Errorf("%s: %w", k, err)
	}
	return nil
}
