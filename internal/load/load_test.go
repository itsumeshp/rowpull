package load

import (
	"context"
	"errors"
	"net"
	"strings"
	"testing"

	"github.com/itsumeshp/rowpull/internal/source"
)

func TestLocalAddress(t *testing.T) {
	old := resolver
	defer func() { resolver = old }()
	resolver = func(_ context.Context, host string) ([]net.IPAddr, error) {
		ips := map[string][]string{
			"localhost": {"::1", "127.0.0.1"}, "db.test": {"10.0.0.5"}, "both.test": {"127.0.0.1", "10.0.0.5"}, "none.test": {},
		}[host]
		if ips == nil {
			return nil, errors.New("no such host")
		}
		var out []net.IPAddr
		for _, ip := range ips {
			out = append(out, net.IPAddr{IP: net.ParseIP(ip)})
		}
		return out, nil
	}
	tests := []struct{ network, addr, want string }{
		{"tcp", "127.0.0.1:3306", "127.0.0.1:3306"},
		{"tcp", "127.8.8.8:3306", "127.8.8.8:3306"},
		{"tcp", "[::1]:3306", "[::1]:3306"},
		{"tcp", "localhost:3306", "127.0.0.1:3306"},
		{"unix", "/run/mysqld/mysqld.sock", "/run/mysqld/mysqld.sock"},
		{"unix", "mysqld.sock", ""},
		{"tcp", "10.0.0.5:3306", ""},
		{"tcp", "0.0.0.0:3306", ""},
		{"tcp", "[::]:3306", ""},
		{"tcp", "192.168.1.4:3306", ""},
		{"tcp", "db.test:3306", ""},
		{"tcp", "both.test:3306", ""}, // One of its addresses is somewhere else.
		{"tcp", "none.test:3306", ""},
		{"tcp", "unknown.test:3306", ""},
		{"tcp", "127.0.0.1.db.test:3306", ""},
		{"tcp", ":3306", ""},
		{"ssh", "127.0.0.1:3306", ""},
	}
	for _, tt := range tests {
		got, err := localAddress(context.Background(), tt.network, tt.addr)
		if got != tt.want || (err == nil) != (tt.want != "") {
			t.Errorf("%s %s: got %q, %v, want %q", tt.network, tt.addr, got, err, tt.want)
		}
	}
}

func TestOpenRefusesWithoutPassword(t *testing.T) {
	for _, dsn := range []string{"u:hunter2@tcp(10.0.0.5:3306)/d", "u:hunter2@nowhere", "u:hunter2@tcp(127.0.0.1:1)/", "u:hunter2@tcp(127.0.0.1:1)/d"} {
		target, err := Open(context.Background(), dsn)
		if err == nil {
			_ = target.Close()
			t.Fatalf("%s was accepted", dsn)
		}
		if strings.Contains(err.Error(), "hunter2") {
			t.Errorf("the error shows the password: %v", err)
		}
	}
}

func TestCheckNotSource(t *testing.T) {
	const a, b = "11111111-1111-1111-1111-111111111111", "22222222-2222-2222-2222-222222222222"
	at := func(server, database string) source.Identity {
		return source.Identity{Server: server, Database: database}
	}
	replica := at(b, "shop")
	replica.History = a + ":1-9"
	tests := []struct {
		name                   string
		local, source          source.Identity
		sourceLocal, allowSame bool
		refused                string
		related                bool
	}{
		{"the source itself", at(a, "shop"), at(a, "shop"), true, true, "source database itself", false},
		{"the same name in capitals", at(a, "SHOP"), at(a, "shop"), true, true, "source database itself", false},
		{"another database there", at(a, "local"), at(a, "shop"), true, false, "--allow-same-server", false},
		{"another database there, allowed", at(a, "local"), at(a, "shop"), true, true, "", false},
		{"a tunnel to a remote source", at(a, "local"), at(a, "shop"), false, false, "not on this machine", false},
		{"a tunnel to a remote source, allowed", at(a, "local"), at(a, "shop"), false, true, "not on this machine", false},
		{"another server", at(b, "shop"), at(a, "shop"), false, false, "", false},
		{"a replica", replica, at(a, "shop"), false, false, "", true},
		{"unknown server", at("", "local"), at(a, "shop"), true, true, "cannot tell", false},
	}
	for _, tt := range tests {
		related, err := (&Target{id: tt.local}).CheckNotSource(tt.source, tt.sourceLocal, tt.allowSame)
		if (err != nil) != (tt.refused != "") || err != nil && !strings.Contains(err.Error(), tt.refused) || related != tt.related {
			t.Errorf("%s: related %v, %v", tt.name, related, err)
		}
	}
}
