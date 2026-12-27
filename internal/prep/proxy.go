package prep

import (
	"errors"
	"io"
	"net"
	"net/http"
	"net/netip"
	"syscall"
	"time"
)

var special = func() (out []netip.Prefix) {
	for _, s := range []string{"0.0.0.0/8", "100.64.0.0/10", "192.0.0.0/24", "192.0.2.0/24", "192.88.99.0/24", "198.18.0.0/15",
		"198.51.100.0/24", "203.0.113.0/24", "240.0.0.0/4", "64:ff9b::/96", "64:ff9b:1::/48", "100::/64", "2001::/23",
		"2001:db8::/32", "2002::/16", "fec0::/10"} {
		out = append(out, netip.MustParsePrefix(s))
	}
	return
}()

// Public tells whether an address is out on the Internet, and not this machine or its network.
func Public(a netip.Addr) bool {
	a = a.Unmap()
	if !a.IsValid() || !a.IsGlobalUnicast() || a.IsPrivate() {
		return false
	}
	for _, p := range special {
		if p.Contains(a) {
			return false
		}
	}
	// Homes have public IPv6 addresses: anything next to this machine is local too.
	is, err := net.InterfaceAddrs()
	if err != nil {
		return false
	}
	for _, i := range is {
		if n, ok := i.(*net.IPNet); ok {
			if n.Contains(a.AsSlice()) {
				return false
			}
			if own, ok := netip.AddrFromSlice(n.IP); ok && own.Is6() && a.Is6() && own.IsGlobalUnicast() && !own.IsPrivate() {
				if p, err := own.Prefix(56); err == nil && p.Contains(a) {
					return false
				}
			}
		}
	}
	return true
}

var errBlocked = errors.New("blocked: only public addresses on ports 80 and 443")

// Proxy lets the box that installs tools reach the Internet, but not the local network. The check is
// made on the address really dialled, so a name that points to a local address is refused too.
func Proxy() http.Handler {
	d := &net.Dialer{Timeout: 20 * time.Second, Control: func(_, addr string, _ syscall.RawConn) error {
		a, err := netip.ParseAddrPort(addr)
		if err != nil || a.Port() != 80 && a.Port() != 443 || !Public(a.Addr()) {
			return errBlocked
		}
		return nil
	}}
	t := &http.Transport{DialContext: d.DialContext, Proxy: nil, DisableCompression: true, IdleConnTimeout: 30 * time.Second}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodConnect {
			up, err := d.DialContext(r.Context(), "tcp", r.Host)
			if err != nil {
				http.Error(w, err.Error(), http.StatusForbidden)
				return
			}
			defer up.Close()
			c, buf, err := http.NewResponseController(w).Hijack()
			if err != nil {
				return
			}
			defer c.Close()
			io.WriteString(c, "HTTP/1.1 200 OK\r\n\r\n")
			go func() { io.Copy(up, buf); up.(*net.TCPConn).CloseWrite() }()
			io.Copy(c, up)
			return
		}
		if r.URL.Scheme != "http" || r.URL.Host == "" {
			http.Error(w, "this is a proxy", http.StatusBadRequest)
			return
		}
		r.RequestURI = ""
		r.Header.Del("Proxy-Connection")
		r.Header.Del("Proxy-Authorization")
		res, err := t.RoundTrip(r)
		if err != nil {
			http.Error(w, err.Error(), http.StatusForbidden)
			return
		}
		defer res.Body.Close()
		for k, v := range res.Header {
			w.Header()[k] = v
		}
		w.WriteHeader(res.StatusCode)
		io.Copy(w, res.Body)
	})
}
