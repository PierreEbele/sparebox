package worker

import "testing"

func TestUnitPath(t *testing.T) {
	t.Setenv("XDG_CONFIG_HOME", "/only/in/the/terminal")
	if p := unitPath("HOME=/home/me\n", "/home/me", service); p != "/home/me/.config/systemd/user/sparebox.service" {
		t.Error(p)
	}
	if p := unitPath("XDG_CONFIG_HOME=/conf\nHOME=/home/me\n", "/home/me", service); p != "/conf/systemd/user/sparebox.service" {
		t.Error(p)
	}
}
