package netguard

import (
	"context"
	"errors"
	"net"
	"testing"
)

type fakeResolver map[string][]string

func (f fakeResolver) LookupIPAddr(_ context.Context, host string) ([]net.IPAddr, error) {
	ips, ok := f[host]
	if !ok {
		return nil, &net.DNSError{Err: "no such host", Name: host, IsNotFound: true}
	}
	out := make([]net.IPAddr, 0, len(ips))
	for _, s := range ips {
		out = append(out, net.IPAddr{IP: net.ParseIP(s)})
	}
	return out, nil
}

func TestIsBlocked(t *testing.T) {
	for _, ip := range []string{"127.0.0.1", "10.2.3.4", "172.16.0.1", "192.168.1.1", "169.254.169.254", "100.64.0.1", "::1", "fd00::1", "fe80::1", "0.0.0.0", "::ffff:127.0.0.1",
		// NAT64, IPv4-compatible, IPv4-translated and 6to4 forms of private IPv4.
		"64:ff9b::a00:1", "64:ff9b:1::a9fe:a9fe", "::7f00:1", "::ffff:0:a00:1", "2002:7f00:1::1", "2002:a9fe:a9fe::", "2002:c0a8:101::1",
		// Teredo, discard-only, documentation and other reserved ranges.
		"2001:0:4136:e378:8000:63bf:3fff:fdd2", "100::1", "2001:db8::1", "3fff::1", "2001:2::1", "fec0::1", "5f00::1",
		"192.0.2.1", "198.51.100.7", "203.0.113.9", "192.88.99.1", "224.0.0.1", "255.255.255.255", "ff02::1"} {
		if !IsBlocked(net.ParseIP(ip)) {
			t.Errorf("%s must be blocked", ip)
		}
	}
	for _, ip := range []string{"93.184.216.34", "1.1.1.1", "2606:4700::1111", "2002:5db8:d822::1" /* 6to4 of a public IPv4 */} {
		if IsBlocked(net.ParseIP(ip)) {
			t.Errorf("%s must be allowed", ip)
		}
	}
	if !IsBlocked(nil) {
		t.Fatal("an unparseable address is blocked")
	}
}

// recorder dials nothing: it records the addresses asked for and
// returns one end of a pipe.
type recorder struct{ dialed []string }

func (r *recorder) dial(_ context.Context, _, addr string) (net.Conn, error) {
	r.dialed = append(r.dialed, addr)
	c, s := net.Pipe()
	_ = s.Close()
	return c, nil
}

func TestDial(t *testing.T) {
	ctx := context.Background()
	res := fakeResolver{
		"public.example":  {"93.184.216.34"},
		"private.example": {"10.0.0.1"},
		"meta.example":    {"169.254.169.254"},
		"mixed.example":   {"127.0.0.1", "93.184.216.34"},
	}
	rec := &recorder{}
	dial := Dial(res, rec.dial, nil)
	if _, err := dial(ctx, "tcp", "no-port"); err == nil {
		t.Fatal("an address without a port is an error")
	}
	if _, err := dial(ctx, "tcp", "unknown.example:443"); err == nil || errors.Is(err, ErrBlocked) {
		t.Fatalf("a resolution error is returned as such: %v", err)
	}
	for _, addr := range []string{"127.0.0.1:443", "private.example:443", "meta.example:80", "[::1]:443", "[::ffff:a9fe:a9fe]:80"} {
		if _, err := dial(ctx, "tcp", addr); !errors.Is(err, ErrBlocked) {
			t.Errorf("%s: want blocked, got %v", addr, err)
		}
	}
	if len(rec.dialed) != 0 {
		t.Fatalf("a blocked address is never dialed: %v", rec.dialed)
	}
	c, err := dial(ctx, "tcp", "public.example:443")
	if err != nil || len(rec.dialed) != 1 || rec.dialed[0] != "93.184.216.34:443" {
		t.Fatalf("the resolved address is dialed, not the name: %v %v", err, rec.dialed)
	}
	_ = c.Close()
	c, err = dial(ctx, "tcp", "mixed.example:443")
	if err != nil || rec.dialed[len(rec.dialed)-1] != "93.184.216.34:443" {
		t.Fatalf("only the public answer of a mixed name is dialed: %v %v", err, rec.dialed)
	}
	_ = c.Close()

	failing := Dial(res, func(context.Context, string, string) (net.Conn, error) { return nil, errors.New("refused") }, nil)
	if _, err := failing(ctx, "tcp", "public.example:443"); err == nil || err.Error() != "refused" {
		t.Fatalf("the dial error is returned: %v", err)
	}
}

func TestDialAllowPrivate(t *testing.T) {
	ctx := context.Background()
	res := fakeResolver{"registry.lan": {"192.168.1.20"}, "other.lan": {"192.168.1.21"}}
	rec := &recorder{}
	asked := ""
	dial := Dial(res, rec.dial, func(host string) bool {
		asked = host
		return host == "registry.lan"
	})
	c, err := dial(ctx, "tcp", "registry.lan:5000")
	if err != nil || rec.dialed[0] != "192.168.1.20:5000" || asked != "registry.lan" {
		t.Fatalf("an allowed private host is dialed at its checked address: %v %v %q", err, rec.dialed, asked)
	}
	_ = c.Close()
	if _, err := dial(ctx, "tcp", "other.lan:5000"); !errors.Is(err, ErrBlocked) {
		t.Fatalf("the opt-in is per host: %v", err)
	}
}
