package hub

import (
	"errors"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"github.com/PierreEbele/sparebox/internal/proto"
)

var secretRE = regexp.MustCompile(`(?i)(bearer |password|passwd|mot de passe|api[_-]?key|secret|token)\S*\s*[=:]\s*\S|-----BEGIN|\b(sk|ghp|gho|ghs|glpat|github_pat|xox[abprs]|AKIA)[-_A-Z0-9][A-Za-z0-9_-]{10}|\b[A-Za-z0-9_-]{40,}\b`)

// about reads the machine of a note: "- 2026-01-31 @name [project] text". Most notes have none.
var about = regexp.MustCompile(`^- [0-9]{4}-[0-9]{2}-[0-9]{2} @([a-z0-9-]+) \[`)

func aboutMachine(line string) string {
	if m := about.FindStringSubmatch(line); m != nil {
		return m[1]
	}
	return ""
}

// Notes returns the tips agents left for each other. With a machine, only the ones about it and the
// ones that hold everywhere.
func (s *Store) Notes(word, machine string) []string {
	b, _ := os.ReadFile(filepath.Join(s.Dir, "notes.md"))
	var out []string
	for _, l := range strings.Split(string(b), "\n") {
		if l != "" && strings.Contains(strings.ToLower(l), strings.ToLower(word)) &&
			(machine == "" || aboutMachine(l) == "" || aboutMachine(l) == machine) {
			out = append(out, l)
		}
	}
	return out
}

func (s *Store) AddNote(text, project, machine string) error {
	if machine != "" {
		if _, err := s.Machine(machine); err != nil {
			return err
		}
	}
	text = proto.Clean(strings.Join(strings.Fields(text), " "), 601)
	if n := len([]rune(text)); n < 10 || n > 600 {
		return errors.New("a note is 10 to 600 characters long")
	}
	if secretRE.MatchString(text) {
		return errors.New("refused: this looks like a secret")
	}
	return s.Lock(func() error {
		all := s.Notes("", "")
		for _, l := range all {
			if m := aboutMachine(l); (m == "" || m == machine) && strings.Contains(l, text) {
				return errors.New("already noted")
			}
		}
		where := ""
		if machine != "" {
			where = " @" + machine
		}
		all = append(all, "- "+time.Now().Format("2006-01-02")+where+" ["+proto.Clean(project, 40)+"] "+text)
		if len(all) > 200 {
			all = all[len(all)-200:]
		}
		return proto.WriteFile(filepath.Join(s.Dir, "notes.md"), []byte(strings.Join(all, "\n")+"\n"), 0o600)
	})
}
