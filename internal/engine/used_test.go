package engine

import (
	"os"
	"path/filepath"
	"testing"
)

func TestUsed(t *testing.T) {
	d := t.TempDir()
	if c, m := Used(""); c != nil || m != nil {
		t.Error("no box, no measure")
	}
	if c, m := Used(d); c != nil || m != nil {
		t.Error("unknown is not zero")
	}
	os.WriteFile(filepath.Join(d, "cpu.stat"), []byte("usage_usec 2500000\nuser_usec 2000000\n"), 0o600)
	if c, m := Used(d); c == nil || *c != 2.5 || m != nil { // Linux before 5.19
		t.Error(c, m)
	}
	os.WriteFile(filepath.Join(d, "memory.peak"), []byte("1048577\n"), 0o600)
	if _, m := Used(d); m == nil || *m != 2 {
		t.Error(m)
	}
}
