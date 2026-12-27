// Package pack moves files between the hub and a box. Everything it extracts is treated as hostile.
package pack

import (
	"archive/tar"
	"bufio"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"strings"
)

// Never holds the patterns of files that never leave the hub.
var Never = []string{".git", ".env", ".env.*", "*.pem", "*.key", "*.p12", "*.pfx", "*.kdbx", "*.keystore", "*.jks",
	"id_rsa*", "id_ed25519*", "id_ecdsa*", "id_dsa*", "auth.json", ".credentials*", "credentials", "credentials.*",
	".npmrc", ".pypirc", ".netrc", "_netrc", ".pgpass", ".git-credentials", ".htpasswd", ".ssh", ".aws", ".gnupg", ".kube",
	".docker", ".azure", ".sparebox", "secrets.*", "*.tfstate", "*.tfstate.*", "service-account*.json"}

// IgnoreFile lists more patterns, one per line, at the root of a project.
const IgnoreFile = ".spareboxignore"

func Ignored(root string) ([]string, error) {
	f, err := os.Open(filepath.Join(root, IgnoreFile))
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	defer f.Close()
	var out []string
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		if l := strings.TrimSpace(sc.Text()); l != "" && l[0] != '#' {
			out = append(out, l)
		}
	}
	return out, sc.Err()
}

// Match compares a pattern with a path or with its last part.
func Match(patterns []string, rel string) bool {
	for _, p := range patterns {
		p = strings.TrimPrefix(strings.TrimSuffix(p, "/"), "./")
		if ok, _ := path.Match(strings.ToLower(p), strings.ToLower(path.Base(rel))); ok {
			return true
		}
		if ok, _ := path.Match(p, rel); ok {
			return true
		}
	}
	return false
}

// Create writes the wanted files under root to w. skip returns true for what must stay out.
func Create(w io.Writer, root string, from []string, skip func(rel string) bool) error {
	r, err := os.OpenRoot(root)
	if err != nil {
		return err
	}
	defer r.Close()
	t := tar.NewWriter(w)
	for _, start := range from {
		err := fs.WalkDir(r.FS(), path.Clean(filepath.ToSlash(start)), func(rel string, d fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			if rel == "." {
				return nil
			}
			if skip != nil && skip(rel) {
				if d.IsDir() {
					return fs.SkipDir
				}
				return nil
			}
			return add(t, r, rel)
		})
		if err != nil {
			return err
		}
	}
	return t.Close()
}

func add(t *tar.Writer, r *os.Root, rel string) error {
	i, err := r.Lstat(rel)
	if err != nil {
		return err
	}
	h := &tar.Header{Name: rel, Mode: int64(i.Mode().Perm()), ModTime: i.ModTime(), Format: tar.FormatPAX}
	switch {
	case i.IsDir():
		h.Typeflag, h.Name = tar.TypeDir, rel+"/"
		return t.WriteHeader(h)
	case i.Mode()&fs.ModeSymlink != 0:
		if h.Linkname, err = r.Readlink(rel); err != nil {
			return err
		}
		h.Typeflag = tar.TypeSymlink
		return t.WriteHeader(h)
	case !i.Mode().IsRegular():
		return nil
	}
	f, err := r.Open(rel)
	if err != nil {
		return err
	}
	defer f.Close()
	if i, err = f.Stat(); err != nil {
		return err
	}
	h.Typeflag, h.Size = tar.TypeReg, i.Size()
	if err := t.WriteHeader(h); err != nil {
		return err
	}
	if n, err := io.Copy(t, io.LimitReader(f, h.Size)); err != nil {
		return err
	} else if n < h.Size {
		return fmt.Errorf("%s changed while it was being read", rel)
	}
	return nil
}

// ExtractInput unpacks a project inside a box.
func ExtractInput(in io.Reader, root string) error {
	return extract(in, root, func(h *tar.Header, name string) (string, bool) { return name, true }, true)
}

// ExtractResults unpacks what came back from a machine. Only regular files and folders under the
// requested paths are kept, never inside a .git folder, and os.Root blocks any way out of root.
// place may rename or refuse a file.
func ExtractResults(in io.Reader, root string, wanted []string, place func(name string) (string, bool)) (skipped []string, err error) {
	err = extract(in, root, func(h *tar.Header, name string) (string, bool) {
		ok := h.Typeflag == tar.TypeReg || h.Typeflag == tar.TypeDir
		under := false
		for _, w := range wanted {
			w = path.Clean(w)
			under = under || name == w || strings.HasPrefix(name, w+"/")
		}
		for _, p := range strings.Split(name, "/") {
			ok = ok && !strings.EqualFold(p, ".git")
		}
		if ok && under && h.Typeflag == tar.TypeReg {
			name, ok = place(name)
		}
		if !ok || !under {
			if len(skipped) < 20 {
				skipped = append(skipped, name)
			}
			return "", false
		}
		return name, true
	}, false)
	return skipped, err
}

// CheckResult refuses result paths that would let a job touch more than what was asked for.
func CheckResult(p string) error {
	c := path.Clean(p)
	if p == "" || path.IsAbs(p) || c == "." || c == ".." || strings.HasPrefix(c, "../") {
		return fmt.Errorf("result %q: name a file or a folder inside the project", p)
	}
	for _, x := range strings.Split(c, "/") {
		if strings.EqualFold(x, ".git") {
			return fmt.Errorf("result %q: .git is never brought back", p)
		}
	}
	return nil
}

func extract(in io.Reader, root string, choose func(*tar.Header, string) (string, bool), links bool) error {
	r, err := os.OpenRoot(root)
	if err != nil {
		return err
	}
	defer r.Close()
	t := tar.NewReader(in)
	for {
		h, err := t.Next()
		if err == io.EOF {
			// Read the padding too, or the sender gets a broken pipe.
			_, err = io.Copy(io.Discard, in)
			return err
		}
		if err != nil {
			return err
		}
		name := path.Clean(h.Name)
		if !filepath.IsLocal(name) || name == "." || strings.ContainsRune(name, 0) {
			continue
		}
		name, ok := choose(h, name)
		if !ok {
			continue
		}
		mode := fs.FileMode(h.Mode).Perm()
		if d := path.Dir(name); d != "." {
			if err := r.MkdirAll(d, 0o755); err != nil {
				return err
			}
		}
		switch h.Typeflag {
		case tar.TypeDir:
			if err := r.MkdirAll(name, mode|0o700); err != nil {
				return err
			}
		case tar.TypeSymlink:
			if links {
				r.Remove(name)
				if err := r.Symlink(h.Linkname, name); err != nil {
					return err
				}
			}
		case tar.TypeReg:
			if err := write(r, name, mode|0o600, h, t); err != nil {
				return err
			}
		}
	}
}

func write(r *os.Root, name string, mode fs.FileMode, h *tar.Header, in io.Reader) error {
	tmp := path.Join(path.Dir(name), fmt.Sprintf(".sparebox-%d.part", os.Getpid()))
	r.Remove(tmp)
	f, err := r.OpenFile(tmp, os.O_CREATE|os.O_EXCL|os.O_WRONLY, mode)
	if err != nil {
		return err
	}
	_, err = io.Copy(f, in)
	if e := f.Close(); err == nil {
		err = e
	}
	if err == nil {
		err = r.Rename(tmp, name)
	}
	if err != nil {
		r.Remove(tmp)
		return err
	}
	r.Chtimes(name, h.ModTime, h.ModTime)
	return nil
}
