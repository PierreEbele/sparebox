package hub

import (
	"os"
	"strings"
	"testing"
)

func TestDefaultSettings(t *testing.T) {
	setup(t)
	d, err := LoadDefaults()
	if err != nil || d != (Defaults{}) {
		t.Fatal(d, err)
	}
	all := "image=kit cpus=0.5 memory=1536m minutes=30 third-party=on retry=on"
	for _, kv := range strings.Fields(all) {
		if err := d.Set(kv); err != nil {
			t.Error(err)
		}
	}
	if err := d.Save(); err != nil {
		t.Fatal(err)
	}
	if i, _ := os.Stat(defaultsPath()); i.Mode().Perm() != 0o600 {
		t.Error("others can read it:", i.Mode())
	}
	if d, _ = LoadDefaults(); strings.Join(d.Lines(), " ") != all {
		t.Error(d.Lines())
	}
	for _, kv := range []string{"image=../x", "image=none", "image=-x", "cpus=0", "cpus=-1", "cpus=NaN", "cpus=2x", "memory=6", "memory=1m", "memory=-1g",
		"minutes=0", "minutes=721", "third-party=yes", "retry=1", "tools=off", "image", "=x"} {
		if x := d; x.Set(kv) == nil {
			t.Error("accepted:", kv)
		}
	}
	for _, kv := range []string{"image=", "cpus=", "memory=", "minutes=", "third-party=off", "retry="} {
		if err := d.Set(kv); err != nil {
			t.Error(kv, err)
		}
	}
	if err := d.Save(); err != nil || d != (Defaults{}) {
		t.Error(d, err)
	}
	if _, err := os.Stat(defaultsPath()); err == nil {
		t.Error("the empty file stays")
	}
	os.WriteFile(defaultsPath(), []byte("{"), 0o600)
	if _, err := LoadDefaults(); err == nil {
		t.Error("a broken file was ignored")
	}
}
