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

// Notes returns the tips agents left for each other.
func (s *Store) Notes(word string) []string {
	b, _ := os.ReadFile(filepath.Join(s.Dir, "notes.md"))
	var out []string
	for _, l := range strings.Split(string(b), "\n") {
		if l != "" && strings.Contains(strings.ToLower(l), strings.ToLower(word)) {
			out = append(out, l)
		}
	}
	return out
}

func (s *Store) AddNote(text, project string) error {
	text = proto.Clean(strings.Join(strings.Fields(text), " "), 601)
	if n := len([]rune(text)); n < 10 || n > 600 {
		return errors.New("a note is 10 to 600 characters long")
	}
	if secretRE.MatchString(text) {
		return errors.New("refused: this looks like a secret")
	}
	return s.Lock(func() error {
		all := s.Notes("")
		for _, l := range all {
			if strings.Contains(l, text) {
				return errors.New("already noted")
			}
		}
		all = append(all, "- "+time.Now().Format("2006-01-02")+" ["+proto.Clean(project, 40)+"] "+text)
		if len(all) > 200 {
			all = all[len(all)-200:]
		}
		return proto.WriteFile(filepath.Join(s.Dir, "notes.md"), []byte(strings.Join(all, "\n")+"\n"), 0o600)
	})
}
