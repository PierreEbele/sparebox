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
	for _, w := range []string{"image=kit", "cores (6)", "memory (7g)", "minutes (30, 720", "sparebox.private", "--private", "--retry=false", "do not add either by yourself"} {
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

func TestPickMachine(t *testing.T) {
	for in, want := range map[string]string{
		"--on|vm|a tip": "vm:a tip", "a tip|-on|vm": "vm:a tip", "--on=vm|a|tip": "vm:a tip", "a tip|--on=vm": "vm:a tip",
		"use|--on|pc|for|video": ":use --on pc for video", "a tip about --on pc": ":a tip about --on pc", "a tip": ":a tip", "a tip|--on": "error", "": ":",
	} {
		rest, on, err := pickMachine(strings.Split(in, "|"))
		got := on + ":" + strings.Join(rest, " ")
		if err != nil {
			got = "error"
		}
		if got != want {
			t.Errorf("%q: %q", in, got)
		}
	}
}
