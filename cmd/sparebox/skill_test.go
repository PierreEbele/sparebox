package main

import (
	"strings"
	"testing"

	"github.com/PierreEbele/sparebox/internal/hub"
)

func TestSkill(t *testing.T) {
	if skillFor(hub.Defaults{}) != skill {
		t.Error("changed without any setting")
	}
	got := skillFor(hub.Defaults{Image: "kit", CPUs: 6, MemoryMB: 7168, Minutes: 30, ThirdParty: true, Retry: true})
	for _, w := range []string{"image=kit", "cores (6)", "memory (7g)", "minutes (30, 720", "sparebox.private", "--private", "--retry=false"} {
		if !strings.Contains(got, w) {
			t.Error("missing:", w)
		}
	}
	if strings.Contains(got, "Do not add either") {
		t.Error("says the opposite of the settings")
	}
	if got := skillFor(hub.Defaults{CPUs: 6}); !strings.Contains(got, "Do not add either") || strings.Contains(got, "sparebox.private") {
		t.Error("a third party is not allowed here")
	}
}
