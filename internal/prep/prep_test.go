package prep

import (
	"net/netip"
	"testing"
)

func TestParse(t *testing.T) {
	a, err := Parse("# tools\napt: jq ffmpeg\npip: numpy==2.1 uvicorn[standard]\nnpm: @types/node typescript@5\napt: jq\n")
	if err != nil {
		t.Fatal(err)
	}
	b, _ := Parse("npm: typescript@5 @types/node\napt: ffmpeg jq\npip: uvicorn[standard] numpy==2.1")
	if a.Hash("x") != b.Hash("x") || a.Hash("x") == a.Hash("y") {
		t.Error("the same tools must give the same image, for one base")
	}
	for _, bad := range []string{"apt: -o=x", "apt: a;reboot", "apt: $(id)", "pip: --index-url=http://x", "pip: git+https://x/y", "pip: a'b",
		"npm: ../x", "npm: http://x", "run: id", "ffmpeg", "apt: ./x.deb"} {
		if _, err := Parse(bad); err == nil {
			t.Errorf("%q accepted", bad)
		}
	}
}

func TestPublic(t *testing.T) {
	for _, a := range []string{"127.0.0.1", "10.0.0.1", "192.168.1.1", "172.17.0.1", "169.254.169.254", "100.100.1.1", "0.0.0.0", "224.0.0.1",
		"255.255.255.255", "::1", "::", "fe80::1", "fd00::1", "::ffff:192.168.1.1", "64:ff9b::c0a8:101", "2002:c0a8:101::1", "ff02::1"} {
		if Public(netip.MustParseAddr(a)) {
			t.Errorf("%s should be blocked", a)
		}
	}
	for _, a := range []string{"1.1.1.1", "151.101.2.132", "2606:4700:4700::1111"} {
		if !Public(netip.MustParseAddr(a)) {
			t.Errorf("%s should be allowed", a)
		}
	}
}
