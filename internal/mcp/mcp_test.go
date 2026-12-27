package mcp

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/PierreEbele/sparebox/internal/hub"
)

func TestDefaultsAreTold(t *testing.T) {
	d := t.TempDir()
	t.Setenv("SPAREBOX_HOME", d)
	os.MkdirAll(filepath.Join(d, "hub"), 0o700)
	text := func(v any) string { b, _ := json.Marshal(v); return string(b) }
	plain := text(tools)
	if text(offered()) != plain {
		t.Error("changed without any setting")
	}
	x := hub.Defaults{Image: "kit", CPUs: 6, MemoryMB: 7168, ThirdParty: true, Retry: true}
	if err := x.Save(); err != nil {
		t.Fatal(err)
	}
	got := text(offered())
	for _, w := range []string{"image=kit", "Cores, 6 by default", "7168 by default", "third-party=on", "sparebox.private"} {
		if !strings.Contains(got, w) {
			t.Error("missing:", w)
		}
	}
	if strings.Contains(got, "Only if the user agreed") {
		t.Error("says the opposite of the settings")
	}
	if text(tools) != plain {
		t.Error("the plain list was changed")
	}
}

func TestSilenceIsNotAnAnswer(t *testing.T) {
	var a arguments
	json.Unmarshal([]byte(`{"dir":"/x","command":"true","retry":false}`), &a)
	if a.ThirdParty != nil || a.Retry == nil || *a.Retry {
		t.Error(a.ThirdParty, a.Retry)
	}
}
