// Package prep turns a short list of tools into an image, without ever seeing the project.
package prep

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"regexp"
	"slices"
	"strings"
)

// File is the list of tools at the root of a project.
const File = "sparebox.tools"

type Recipe struct{ Apt, Pip, Npm []string }

var valid = map[string]*regexp.Regexp{
	"apt": regexp.MustCompile(`^[a-z0-9][a-z0-9.+-]+(=[A-Za-z0-9.+:~-]+)?$`),
	"pip": regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]*(\[[A-Za-z0-9,_-]+\])?((==|>=|<=|~=)[A-Za-z0-9.*+!-]+)?$`),
	"npm": regexp.MustCompile(`^(@[a-z0-9][a-z0-9._-]*/)?[a-z0-9][a-z0-9._-]*(@[A-Za-z0-9.^~-]+)?$`),
}

// Parse reads lines such as "apt: ffmpeg jq". Only plain package names are accepted: no address, no option.
func Parse(text string) (Recipe, error) {
	var r Recipe
	if len(text) > 16<<10 {
		return r, fmt.Errorf("%s is too long", File)
	}
	for i, l := range strings.Split(text, "\n") {
		l, _, _ = strings.Cut(l, "#")
		if l = strings.TrimSpace(l); l == "" {
			continue
		}
		k, v, ok := strings.Cut(l, ":")
		re := valid[strings.TrimSpace(k)]
		if !ok || re == nil {
			return r, fmt.Errorf("%s, line %d: start with \"apt:\", \"pip:\" or \"npm:\"", File, i+1)
		}
		for _, p := range strings.Fields(v) {
			if !re.MatchString(p) {
				return r, fmt.Errorf("%s, line %d: %q is not a package name", File, i+1, p)
			}
			switch strings.TrimSpace(k) {
			case "apt":
				r.Apt = append(r.Apt, p)
			case "pip":
				r.Pip = append(r.Pip, p)
			case "npm":
				r.Npm = append(r.Npm, p)
			}
		}
	}
	for _, l := range []*[]string{&r.Apt, &r.Pip, &r.Npm} {
		slices.Sort(*l)
		*l = slices.Compact(*l)
	}
	return r, nil
}

func (r Recipe) Empty() bool { return len(r.Apt)+len(r.Pip)+len(r.Npm) == 0 }

func (r Recipe) String() string {
	var b strings.Builder
	for _, l := range []struct {
		k string
		v []string
	}{{"apt", r.Apt}, {"pip", r.Pip}, {"npm", r.Npm}} {
		if len(l.v) > 0 {
			fmt.Fprintf(&b, "%s: %s\n", l.k, strings.Join(l.v, " "))
		}
	}
	return b.String()
}

// Hash names the image: same base and same tools, same image.
func (r Recipe) Hash(base string) string {
	h := sha256.Sum256([]byte("1\n" + base + "\n" + r.String()))
	return hex.EncodeToString(h[:8])
}

func (r Recipe) script() string {
	apt := slices.Clone(r.Apt)
	if len(r.Pip) > 0 {
		apt = append(apt, "python3", "python3-pip", "ca-certificates")
	}
	if len(r.Npm) > 0 {
		apt = append(apt, "nodejs", "npm", "ca-certificates")
	}
	s := "set -eu\nexport DEBIAN_FRONTEND=noninteractive\nA='-o APT::Sandbox::User=root -o Acquire::Retries=3'\n" +
		"apt-get $A update -q\n"
	if len(apt) > 0 {
		s += "apt-get $A install -y -q --no-install-recommends -- " + strings.Join(apt, " ") + "\n"
	}
	if len(r.Pip) > 0 {
		s += "pip3 install --break-system-packages --no-cache-dir --root-user-action=ignore -- '" + strings.Join(r.Pip, "' '") + "'\n"
	}
	if len(r.Npm) > 0 {
		s += "npm install -g --no-fund --no-audit -- '" + strings.Join(r.Npm, "' '") + "'\n"
	}
	return s + "apt-get clean\nrm -rf /var/lib/apt/lists/* /tmp/* /root/.npm /root/.cache\n"
}
