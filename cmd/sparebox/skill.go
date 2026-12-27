package main

import (
	"cmp"
	"fmt"
	"strings"

	"github.com/PierreEbele/sparebox/internal/hub"
)

// skillFor adapts the instructions to what the owner of the hub chose, so that they never say the opposite.
func skillFor(d hub.Defaults) string {
	if d == (hub.Defaults{}) {
		return skill
	}
	t := skill
	put := func(old, new string) { t = strings.Replace(t, old, new, 1) }

	b := "## Defaults of this server\n\nThe owner chose them for every job. What you write on the line wins, except over a private project.\n\n```\n" + strings.Join(d.Lines(), "\n") + "\n```\n\n"
	if d.Image != "" {
		b += "- Jobs start from the image `" + d.Image + "`, which has its own tools: look with `sparebox run -- 'command -v ffmpeg'`. It is left aside when the project has a `sparebox.tools`, or with `--tools`. `--image none` starts from the plain system.\n"
	}
	if d.Retry {
		b += "- A job whose machine is lost starts again elsewhere. Add `--retry=false` when a command must not run twice.\n"
	}
	if d.ThirdParty {
		b += "- **Machines of a third party are allowed**: a folder may be copied to someone else's computer. To keep a project on the user's own machines, use `--private`, or put an empty file named `sparebox.private` at its root. It covers the folders inside, and wins over everything else. Do it when the user asks, or when the project holds personal or confidential data. Never remove that file by yourself.\n"
	}
	put("## What to know\n", b+"\n## What to know\n")
	put("`-c` cores (2), `-m` memory (4g), `-t` minutes (120, ", fmt.Sprintf("`-c` cores (%g), `-m` memory (%s), `-t` minutes (%d, ",
		cmp.Or(d.CPUs, 2), hub.Memory(cmp.Or(d.MemoryMB, 4096)), cmp.Or(d.Minutes, 120)))
	if d.ThirdParty {
		i := strings.Index(t, "- A machine marked `third party`")
		j := i + strings.Index(t[i:], "\n")
		t = t[:i] + "- A machine marked `third party`, such as a rented one, does not belong to the user. It gets jobs here because the owner allowed it, except the private ones. If `sparebox status` says that each project has to allow it, it gets a job only with `--third-party`, or when the project has a file named `sparebox.third-party`: **do not add either by yourself**, the user has to agree to it for that project." + t[j:]
	}
	return t
}
