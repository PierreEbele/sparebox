package worker

import (
	"strings"
	"testing"

	"github.com/PierreEbele/sparebox/internal/proto"
)

func TestUnitPath(t *testing.T) {
	t.Setenv("XDG_CONFIG_HOME", "/only/in/the/terminal")
	if p := unitPath("HOME=/home/me\n", "/home/me", service); p != "/home/me/.config/systemd/user/sparebox.service" {
		t.Error(p)
	}
	if p := unitPath("XDG_CONFIG_HOME=/conf\nHOME=/home/me\n", "/home/me", service); p != "/conf/systemd/user/sparebox.service" {
		t.Error(p)
	}
}

func TestSmallDisk(t *testing.T) {
	for _, x := range []struct {
		total                float64
		minFree, disk, cache int64
	}{{4, 1, 2, 1}, {19.5, 3, 8, 4}, {100, 15, 40, 20}, {1000, 20, 40, 20}} {
		c := new(Config)
		if c.fitDisk(x.total); c.MinFreeGB != x.minFree || c.DiskGB != x.disk || c.CacheGB != x.cache {
			t.Errorf("%g GB: %+v", x.total, c)
		}
		if s, _ := c.room(x.total, x.total*0.8); s != "" {
			t.Errorf("%g GB: %s", x.total, s)
		}
	}
	old := &Config{MinFreeGB: 20, DiskGB: 40, CacheGB: 20}
	if s, l := old.room(19.5, 15); s != proto.DiskTooSmall || !strings.Contains(l, "never") || !strings.Contains(l, "min-free=3g disk=8g cache=4g") {
		t.Error(s, l)
	}
	if s, l := old.room(100, 12); s != diskFull || !strings.Contains(l, "12.0 GB free") || !strings.Contains(l, "21 GB") {
		t.Error(s, l)
	}
}
