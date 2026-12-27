package pack

import (
	"archive/tar"
	"bytes"
	"os"
	"path/filepath"
	"slices"
	"testing"
)

func archive(t *testing.T, hs ...tar.Header) *bytes.Buffer {
	t.Helper()
	b := new(bytes.Buffer)
	w := tar.NewWriter(b)
	for _, h := range hs {
		body := "evil"
		if h.Typeflag == tar.TypeReg {
			h.Size = int64(len(body))
		}
		h.Mode = 0o6755
		if err := w.WriteHeader(&h); err != nil {
			t.Fatal(err)
		}
		if h.Typeflag == tar.TypeReg {
			w.Write([]byte(body))
		}
	}
	w.Close()
	return b
}

func keep(n string) (string, bool) { return n, true }

func TestHostileResults(t *testing.T) {
	top := t.TempDir()
	root := filepath.Join(top, "project")
	os.MkdirAll(filepath.Join(root, "out"), 0o755)
	os.WriteFile(filepath.Join(root, "main.go"), []byte("mine"), 0o644)
	os.Symlink(top, filepath.Join(root, "out", "exit")) // a link that was already there
	in := archive(t,
		tar.Header{Typeflag: tar.TypeReg, Name: "../escape"},
		tar.Header{Typeflag: tar.TypeReg, Name: "/escape"},
		tar.Header{Typeflag: tar.TypeReg, Name: "out/../../escape"},
		tar.Header{Typeflag: tar.TypeReg, Name: "main.go"},
		tar.Header{Typeflag: tar.TypeReg, Name: "output-not-asked"},
		tar.Header{Typeflag: tar.TypeSymlink, Name: "out/link", Linkname: "/etc"},
		tar.Header{Typeflag: tar.TypeLink, Name: "out/hard", Linkname: "main.go"},
		tar.Header{Typeflag: tar.TypeFifo, Name: "out/fifo"},
		tar.Header{Typeflag: tar.TypeReg, Name: "out/.git/hooks/pre-commit"},
		tar.Header{Typeflag: tar.TypeReg, Name: "out/.GIT/config"},
		tar.Header{Typeflag: tar.TypeReg, Name: "out/good"},
	)
	skipped, err := ExtractResults(in, root, []string{"out"}, keep)
	if err != nil {
		t.Fatal(err)
	}
	if len(skipped) < 6 {
		t.Errorf("skipped only %v", skipped)
	}
	if _, err := ExtractResults(archive(t, tar.Header{Typeflag: tar.TypeReg, Name: "out/exit/escape"}), root, []string{"out"}, keep); err == nil {
		t.Error("wrote through a link that leaves the project")
	}
	if _, err := os.Lstat(filepath.Join(top, "escape")); err == nil {
		t.Error("a file escaped")
	}
	if b, _ := os.ReadFile(filepath.Join(root, "main.go")); string(b) != "mine" {
		t.Error("a file that was not asked for was replaced")
	}
	es, _ := os.ReadDir(filepath.Join(root, "out"))
	var names []string
	for _, e := range es {
		names = append(names, e.Name())
	}
	if !slices.Equal(names, []string{"exit", "good"}) {
		t.Errorf("out holds %v", names)
	}
	if i, err := os.Stat(filepath.Join(root, "out", "good")); err != nil || i.Mode()&os.ModeSetuid != 0 {
		t.Error("special rights were kept", err)
	}
}

func TestSecretsStay(t *testing.T) {
	root := t.TempDir()
	for _, f := range []string{".env", ".env.local", "a/.env", "a/server.pem", "ID_RSA", "id_ed25519", ".git/config", ".ssh/x", "auth.json",
		"a/credentials.json", ".npmrc", "drop/me", "keep.txt", "a/keep.go", "environment.ts", "identity.go"} {
		os.MkdirAll(filepath.Join(root, filepath.Dir(f)), 0o755)
		os.WriteFile(filepath.Join(root, f), []byte("x"), 0o644)
	}
	os.WriteFile(filepath.Join(root, IgnoreFile), []byte("# mine\ndrop/\n"), 0o644)
	more, err := Ignored(root)
	if err != nil {
		t.Fatal(err)
	}
	var b bytes.Buffer
	if err := Create(&b, root, []string{"."}, func(r string) bool { return Match(append(slices.Clone(Never), more...), r) }); err != nil {
		t.Fatal(err)
	}
	var got []string
	r := tar.NewReader(&b)
	for {
		h, err := r.Next()
		if err != nil {
			break
		}
		if h.Typeflag == tar.TypeReg {
			got = append(got, h.Name)
		}
	}
	slices.Sort(got)
	if want := []string{IgnoreFile, "a/keep.go", "environment.ts", "identity.go", "keep.txt"}; !slices.Equal(got, want) {
		t.Errorf("sent %v, want %v", got, want)
	}
}

func TestCheckResult(t *testing.T) {
	for _, p := range []string{"", ".", "./", "..", "../x", "a/../..", "/etc", ".git", "a/.git/hooks", ".Git/x"} {
		if CheckResult(p) == nil {
			t.Errorf("%q accepted", p)
		}
	}
	for _, p := range []string{"out", "a/b.txt", "./dist"} {
		if err := CheckResult(p); err != nil {
			t.Error(err)
		}
	}
}
