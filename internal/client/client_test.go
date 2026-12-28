package client

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/PierreEbele/sparebox/internal/hub"
	"github.com/PierreEbele/sparebox/internal/proto"
)

func store(t *testing.T, defaults ...string) *hub.Store {
	t.Helper()
	d := t.TempDir()
	t.Setenv("SPAREBOX_HOME", d)
	t.Setenv("SPAREBOX_AUTHORIZED_KEYS", filepath.Join(d, "keys"))
	s, err := hub.Open()
	if err != nil {
		t.Fatal(err)
	}
	var x hub.Defaults
	for _, kv := range defaults {
		if err := x.Set(kv); err != nil {
			t.Fatal(err)
		}
	}
	if err := x.Save(); err != nil {
		t.Fatal(err)
	}
	return s
}

func machine(t *testing.T, s *hub.Store, name string, third bool, images ...string) string {
	t.Helper()
	if err := s.AddMachine(name, "ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAA"+strings.Repeat(name[:1], 44)); err != nil {
		t.Fatal(err)
	}
	how := "off"
	if third {
		how = "on"
	}
	if err := s.SetThirdParty(name, how); err != nil {
		t.Fatal(err)
	}
	b, _ := json.Marshal(proto.Beat{CPUs: 8, MemoryMB: 16000, FreeMB: 16000, MaxMinutes: 720, Tools: true, Images: images})
	f := filepath.Join(s.Dir, "machines", name, "beat.json")
	os.WriteFile(f, b, 0o600)
	return f
}

func project(t *testing.T, files ...string) string {
	t.Helper()
	d := t.TempDir()
	for _, f := range append(files, "a") {
		os.MkdirAll(filepath.Dir(filepath.Join(d, f)), 0o755)
		os.WriteFile(filepath.Join(d, f), nil, 0o644)
	}
	return d
}

func send(t *testing.T, s *hub.Store, dir string, f func(*Request)) *proto.Job {
	t.Helper()
	q := Request{Queue: true}
	q.Dir, q.Command = dir, "true"
	if f != nil {
		f(&q)
	}
	sent, err := Submit(s, q)
	if err != nil {
		t.Fatal(err)
	}
	j, err := s.Get(sent.Jobs[0])
	if err != nil {
		t.Fatal(err)
	}
	return j
}

func TestDefaults(t *testing.T) {
	s := store(t)
	machine(t, s, "pc", false, "kit", "other")
	if j := send(t, s, project(t), nil); j.CPUs != 2 || j.MemoryMB != 4096 || j.Minutes != 120 || j.Image != "" || j.Retry || j.ThirdParty {
		t.Errorf("without settings: %+v", j)
	}
	s = store(t, "image=kit", "cpus=4", "memory=6g", "minutes=60", "third-party=on", "retry=on")
	machine(t, s, "pc", false, "kit", "other")
	if j := send(t, s, project(t), nil); j.CPUs != 4 || j.MemoryMB != 6144 || j.Minutes != 60 || j.Image != "kit" || !j.Retry || !j.ThirdParty {
		t.Errorf("settings left aside: %+v", j)
	}
	no := false
	j := send(t, s, project(t), func(q *Request) {
		q.CPUs, q.MemoryMB, q.Minutes, q.Image, q.AskRetry, q.AskThird = 1, 512, 5, "other", &no, &no
	})
	if j.CPUs != 1 || j.MemoryMB != 512 || j.Minutes != 5 || j.Image != "other" || j.Retry || j.ThirdParty {
		t.Errorf("what was asked must win: %+v", j)
	}
	for name, f := range map[string]func(*Request){
		"tools given":   func(q *Request) { q.Tools = "apt: jq" },
		"tools ignored": func(q *Request) { q.NoTools = true },
		"image none":    func(q *Request) { q.Image = hub.NoImage },
	} {
		if j := send(t, s, project(t), f); j.Image != "" {
			t.Errorf("%s: image %q", name, j.Image)
		}
	}
	tools := project(t, "sparebox.tools")
	if j := send(t, s, tools, nil); j.Image != "" {
		t.Error("the project has its own list of tools")
	}
	if j := send(t, s, tools, func(q *Request) { q.Image = "other" }); j.Image != "other" {
		t.Error("the image was asked for")
	}
}

func TestPrivate(t *testing.T) {
	yes, no := true, false
	for _, defaults := range [][]string{nil, {"third-party=on"}} {
		s := store(t, defaults...)
		machine(t, s, "vm", true)
		on := len(defaults) > 0
		inside := project(t, "sub/x", PrivateFile)
		link := project(t)
		os.Symlink("/nonexistent", filepath.Join(link, PrivateFile))
		for name, x := range map[string]struct {
			dir  string
			f    func(*Request)
			want bool
		}{
			"nothing":            {project(t), nil, on},
			"asked":              {project(t), func(q *Request) { q.AskThird = &yes }, true},
			"refused":            {project(t, ThirdPartyFile), func(q *Request) { q.AskThird = &no }, false},
			"file":               {project(t, ThirdPartyFile), nil, true},
			"private":            {project(t, ThirdPartyFile), func(q *Request) { q.AskThird, q.Private = &yes, true }, false},
			"private file":       {project(t, ThirdPartyFile, PrivateFile), func(q *Request) { q.AskThird = &yes }, false},
			"private link":       {link, func(q *Request) { q.AskThird = &yes }, false},
			"part of a private":  {filepath.Join(inside, "sub"), func(q *Request) { q.AskThird = &yes }, false},
			"private one inside": {project(t, "b", "z/deep/"+PrivateFile), func(q *Request) { q.AskThird = &yes }, false},
			"left out of a list": {project(t, "z/"+PrivateFile), func(q *Request) { q.AskThird, q.Exclude = &yes, []string{PrivateFile} }, false},
			"inside, in parts":   {project(t, "v/1", "v/2", "z/"+PrivateFile), func(q *Request) { q.AskThird, q.Each = &yes, "v/*" }, false},
		} {
			q := Request{Queue: true}
			q.Dir, q.Command = x.dir, "true"
			if x.f != nil {
				x.f(&q)
			}
			sent, err := Submit(s, q)
			if !x.want {
				if !errors.Is(err, ErrNobody) || !strings.Contains(err.Error(), "third party") {
					t.Errorf("%v, %s: %v", defaults, name, err)
				}
				continue
			}
			if err != nil {
				t.Errorf("%v, %s: %v", defaults, name, err)
				continue
			}
			if j, _ := s.Get(sent.Jobs[0]); !j.ThirdParty {
				t.Errorf("%v, %s: not allowed", defaults, name)
			}
		}
		// With a machine of the user, the private job is queued, and kept for it.
		machine(t, s, "pc", false)
		for _, d := range []string{inside, project(t, "v/1", "v/2", "z/"+PrivateFile)} {
			for range 2 {
				if j := send(t, s, d, func(q *Request) { q.AskThird, q.Split = &yes, 2 }); j.ThirdParty {
					t.Error("a private job may leave")
				}
			}
		}
		for _, j := range s.Jobs() {
			if strings.Contains(j.Dir, filepath.Base(inside)) && j.ThirdParty {
				t.Error("one part may leave")
			}
		}
	}
}

func TestBadSettingsStopEverything(t *testing.T) {
	s := store(t)
	machine(t, s, "pc", false)
	os.WriteFile(filepath.Join(s.Dir, "defaults.json"), []byte(`{"third_party": true, "minutes": 9999}`), 0o600)
	q := Request{}
	q.Dir, q.Command = project(t), "true"
	if _, err := Submit(s, q); err == nil || !strings.Contains(err.Error(), "minutes") || len(s.Jobs()) != 0 {
		t.Error(err)
	}
}

// A machine that restarts is not gone.
func TestJustLeft(t *testing.T) {
	s := store(t, "retry=on")
	beat := machine(t, s, "pc", false)
	d := project(t)
	leave := func(word string, ago time.Duration) {
		then := time.Now().Add(-ago)
		os.Chtimes(beat, then, then)
		s.Gate("pc", word, nil, nil)
	}
	try := func() error {
		q := Request{Attached: true}
		q.Dir, q.Command = d, "true"
		_, err := Submit(s, q)
		return err
	}
	if leave("rest", 3*time.Second); try() != nil {
		t.Error("it may come back in a moment")
	}
	j := s.Jobs()[0]
	if w := Waiting(s, j); !strings.Contains(w, "just stopped") {
		t.Error(w)
	}
	if s.Sweep(); s.Jobs()[0].Status != proto.Queued {
		t.Error("gave up too early")
	}
	if leave("rest", 40*time.Second); !errors.Is(try(), ErrNobody) {
		t.Error("it did not come back")
	}
	s.Sweep()
	if j, _ = s.Get(j.ID); j.Status != proto.Finished || j.Code != proto.CodeUnavailable {
		t.Error("still waiting, with retry too:", j.Status, j.Code)
	}
	if leave("bye", 3*time.Second); !errors.Is(try(), ErrNobody) {
		t.Error("its owner turned it off: nothing to wait for")
	}
}

// The state of a job is read once a second: one that was over before that still says where it ran.
func TestWaitTellsWhereAShortJobRan(t *testing.T) {
	s := store(t)
	machine(t, s, "pc", false)
	dir := project(t)
	for name, started := range map[string]bool{"started": true, "cancelled before it started": false} {
		j := send(t, s, dir, nil)
		j.Status, j.RunsOn, j.Attempt, j.Offered = proto.Finished, "pc", 1, time.Now().Add(-time.Second)
		j.Started, j.Ended = j.Offered, time.Now()
		if started {
			j.Started = j.Offered.Add(100 * time.Millisecond)
		}
		if err := s.Save(j); err != nil {
			t.Fatal(err)
		}
		var said []string
		err := Wait(t.Context(), s, []string{j.ID}, func(*proto.Job, []byte) {},
			func(j *proto.Job) { said = append(said, "start "+j.RunsOn) }, func(*proto.Job) { said = append(said, "end") })
		want := "end"
		if started {
			want = "start pc, end"
		}
		if got := strings.Join(said, ", "); err != nil || got != want {
			t.Errorf("%s: %q instead of %q, %v", name, got, want, err)
		}
	}
}

// A machine that asks for each project leaves the defaults aside, and nothing else.
func TestAskForEachProject(t *testing.T) {
	yes, no := true, false
	s := store(t, "third-party=on")
	machine(t, s, "vm", true)
	if err := s.SetThirdParty("vm", "ask"); err != nil {
		t.Fatal(err)
	}
	if s.SetThirdParty("vm", "maybe") == nil {
		t.Error("accepted anything")
	}
	for name, x := range map[string]struct {
		dir  string
		f    func(*Request)
		want bool
	}{
		"only the defaults":  {project(t), nil, false},
		"named":              {project(t), func(q *Request) { q.Machine = "vm" }, false},
		"file":               {project(t, ThirdPartyFile), nil, true},
		"asked":              {project(t), func(q *Request) { q.AskThird = &yes }, true},
		"refused":            {project(t, ThirdPartyFile), func(q *Request) { q.AskThird = &no }, false},
		"private":            {project(t, ThirdPartyFile, PrivateFile), func(q *Request) { q.AskThird = &yes }, false},
		"private one inside": {project(t, ThirdPartyFile, "z/"+PrivateFile), nil, false},
	} {
		q := Request{Queue: true}
		q.Dir, q.Command = x.dir, "true"
		if x.f != nil {
			x.f(&q)
		}
		_, err := Submit(s, q)
		if x.want && err != nil || !x.want && (!errors.Is(err, ErrNobody) || !strings.Contains(err.Error(), "third party")) {
			t.Errorf("%s: %v", name, err)
		}
	}
	// Another machine of a third party still follows the defaults.
	machine(t, s, "rented", true)
	j := send(t, s, project(t), nil)
	for _, m := range s.Machines() {
		if got := m.CanEver(j) == ""; got != (m.Name == "rented") {
			t.Errorf("%s: %v", m.Name, got)
		}
	}
}

func TestLabel(t *testing.T) {
	s := store(t)
	machine(t, s, "pc", false)
	try := func(dir string, option *string, f func(*Request)) (*Sent, []*proto.Job, error) {
		t.Helper()
		q := Request{Queue: true, AskLabel: option}
		q.Dir, q.Command = dir, "true"
		if f != nil {
			f(&q)
		}
		sent, err := Submit(s, q)
		if err != nil {
			return nil, nil, err
		}
		js, err := Resolve(s, sent.ID)
		if err != nil {
			t.Fatal(err)
		}
		return sent, js, nil
	}
	with := func(content string) string {
		d := project(t, "in/1.txt", "in/2.txt", "in/3.txt")
		os.WriteFile(filepath.Join(d, LabelFile), []byte(content), 0o644)
		return d
	}
	word := func(v string) *string { return &v }

	for name, c := range map[string]struct {
		dir    string
		option *string
		want   string
	}{
		"nothing":             {project(t), nil, ""},
		"option":              {project(t), word("montage"), "montage"},
		"spaces around it":    {project(t), word(" build-2\n"), "build-2"},
		"file":                {with("\r\n transcription \n"), nil, "transcription"},
		"option over file":    {with("transcription"), word("controle"), "controle"},
		"option over a wrong": {with("Not A Label"), word("controle"), "controle"},
		"the longest":         {with(strings.Repeat("a", 24)), nil, strings.Repeat("a", 24)},
	} {
		sent, js, err := try(c.dir, c.option, nil)
		if err != nil || js[0].Label != c.want || sent.NoLabel != "" {
			t.Errorf("%s: %+v %v", name, js, err)
		}
	}

	// A wrong option stops everything, even when the file is right.
	before := len(s.Jobs())
	for _, v := range []string{"", " ", "Montage", "contrôle", "a b", "a_b", "a\nb", "../a", strings.Repeat("a", 25)} {
		if _, _, err := try(with("montage"), &v, nil); err == nil || !strings.Contains(err.Error(), "24 characters") {
			t.Errorf("option %q: %v", v, err)
		}
	}
	if es, _ := os.ReadDir(filepath.Join(s.Dir, "jobs")); len(es) != before {
		t.Error("something was sent")
	}

	// A wrong file never does.
	wrong := map[string]string{}
	for _, v := range []string{"", "\n", "Montage", "contrôle", "a b", "a\nb", "\x00", strings.Repeat("a", 25), "montage" + strings.Repeat("\n", maxLabelFile)} {
		wrong[strings.ToValidUTF8(v[:min(len(v), 12)], "")+"?"] = with(v)
	}
	other := func(f func(path string) error) string {
		d := project(t)
		if err := f(filepath.Join(d, LabelFile)); err != nil {
			t.Fatal(err)
		}
		return d
	}
	good := filepath.Join(with("montage"), LabelFile)
	wrong["link"] = other(func(p string) error { return os.Symlink(good, p) })
	wrong["dead link"] = other(func(p string) error { return os.Symlink("nowhere", p) })
	wrong["folder"] = other(func(p string) error { return os.Mkdir(p, 0o755) })
	for name, d := range wrong {
		if sent, js, err := try(d, nil, nil); err != nil || js[0].Label != "" || sent.NoLabel == "" {
			t.Errorf("file %q: %+v %v", name, js, err)
		}
	}
	pipe := other(func(p string) error { return syscall.Mkfifo(p, 0o600) })
	if v, err := labelOf(pipe); v != "" || err == nil {
		t.Error("pipe:", v, err)
	}
	if os.Getuid() != 0 {
		shut := with("montage")
		os.Chmod(filepath.Join(shut, LabelFile), 0)
		if v, err := labelOf(shut); v != "" || err == nil {
			t.Error("no right to read it:", v, err)
		}
	}

	// Only the folder that is sent counts, not the ones above.
	if _, js, err := try(filepath.Join(with("montage"), "in"), nil, nil); err != nil || js[0].Label != "" {
		t.Errorf("from a folder above: %+v %v", js, err)
	}

	for name, f := range map[string]func(*Request){
		"each":  func(q *Request) { q.Each = "in/*.txt" },
		"split": func(q *Request) { q.Split = 3 },
	} {
		for from, option := range map[string]*string{"file": nil, "option": word("montage")} {
			_, js, err := try(with("montage"), option, f)
			if err != nil || len(js) != 3 {
				t.Fatal(name, js, err)
			}
			for _, j := range js {
				if j.Label != "montage" {
					t.Errorf("%s, %s: part %d has %q", name, from, j.Part, j.Label)
				}
			}
		}
	}
}
