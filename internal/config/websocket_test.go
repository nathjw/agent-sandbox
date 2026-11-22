package config

import (
	"strings"
	"testing"
)

func TestValidateWebSocketGrantShapeNormalizes(t *testing.T) {
	g, err := ValidateWebSocketGrantShape(WebSocketGrant{
		Host:         "WS.Example.COM",
		PathPrefix:   "/v1/stream/",
		Subprotocols: []string{"protobuf", "json", "json"},
	})
	if err != nil {
		t.Fatal(err)
	}
	if g.Host != "ws.example.com" || g.Port != DefaultWebSocketPort || g.PathPrefix != "/v1/stream" {
		t.Errorf("normalized = %+v, want host ws.example.com port 443 path /v1/stream", g)
	}
	if len(g.Subprotocols) != 2 || g.Subprotocols[0] != "json" || g.Subprotocols[1] != "protobuf" {
		t.Errorf("subprotocols = %v, want [json protobuf]", g.Subprotocols)
	}
}

func TestValidateWebSocketGrantShapeRejects(t *testing.T) {
	cases := []struct {
		name string
		g    WebSocketGrant
		want string
	}{
		{"empty host", WebSocketGrant{PathPrefix: "/"}, "host is required"},
		{"wildcard", WebSocketGrant{Host: "*.example.com", PathPrefix: "/"}, "wildcards are not allowed"},
		{"ip literal", WebSocketGrant{Host: "1.2.3.4", PathPrefix: "/"}, "IP literals are not allowed"},
		{"localhost", WebSocketGrant{Host: "localhost", PathPrefix: "/"}, "loopback names are not allowed"},
		{"port in host", WebSocketGrant{Host: "ws.example.com:443", PathPrefix: "/"}, "put the port in the \"port\" field"},
		{"cleartext port", WebSocketGrant{Host: "ws.example.com", Port: 80, PathPrefix: "/"}, "cleartext ws"},
		{"dns port", WebSocketGrant{Host: "ws.example.com", Port: 53, PathPrefix: "/"}, "reserved"},
		{"proxy port", WebSocketGrant{Host: "ws.example.com", Port: 3128, PathPrefix: "/"}, "reserved"},
		{"missing path", WebSocketGrant{Host: "ws.example.com"}, "pathPrefix is required"},
		{"relative path", WebSocketGrant{Host: "ws.example.com", PathPrefix: "v1"}, "must start with '/'"},
		{"path whitespace", WebSocketGrant{Host: "ws.example.com", PathPrefix: "/v1 stream"}, "invalid character"},
		{"path dotdot", WebSocketGrant{Host: "ws.example.com", PathPrefix: "/v1/../stream"}, "must not contain '..'"},
		{"path double slash", WebSocketGrant{Host: "ws.example.com", PathPrefix: "/v1//stream"}, "must not contain '//'"},
		{"bad subprotocol", WebSocketGrant{Host: "ws.example.com", PathPrefix: "/", Subprotocols: []string{"bad sub"}}, "not a valid WebSocket subprotocol token"},
		{"comment subprotocol", WebSocketGrant{Host: "ws.example.com", PathPrefix: "/", Subprotocols: []string{"foo#bar"}}, "not a valid WebSocket subprotocol token"},
	}
	for _, tc := range cases {
		if _, err := ValidateWebSocketGrantShape(tc.g); err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s: got %v, want error containing %q", tc.name, err, tc.want)
		}
	}
}

// A grant is only an Upgrade permission on an endpoint the HTTP allowlist
// already reaches: bare host covers 443, host:port covers that port, and a
// wildcard covers subdomains but NOT its apex.
func TestValidateWebSocketGrantsCoverage(t *testing.T) {
	allow := map[string][]string{
		"realtime": {"ws.example.com", "*.wild.com", "api.example.com:8443"},
	}
	got, err := ValidateWebSocketGrants([]WebSocketGrant{
		{Host: "ws.example.com", PathPrefix: "/v1/stream"},
		{Host: "api.example.com", Port: 8443, PathPrefix: "/"},
		{Host: "sub.wild.com", PathPrefix: "/socket"},
	}, allow)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 3 {
		t.Fatalf("covered grants = %+v, want 3", got)
	}

	cases := []struct {
		name    string
		g       WebSocketGrant
		want    []string
		notWant []string
	}{
		{"wildcard apex", WebSocketGrant{Host: "wild.com", PathPrefix: "/"}, []string{"does not cover its apex"}, nil},
		{"unlisted port", WebSocketGrant{Host: "ws.example.com", Port: 8443, PathPrefix: "/"}, []string{"not covered", "explicit"}, nil},
		// An entirely unlisted host gets the add-the-host hint only: the port
		// hint is reserved for a host that IS listed but at another port.
		{"unrelated host", WebSocketGrant{Host: "other.example.com", PathPrefix: "/"}, []string{"not covered"}, []string{"bare entry only covers"}},
		{"unrelated host non-443", WebSocketGrant{Host: "other.example.com", Port: 8443, PathPrefix: "/"}, []string{"not covered"}, []string{"bare entry only covers"}},
		// A bare wildcard renders in the 80+443 group, so a non-443 grant on
		// its subdomain can never upgrade: coverage must mirror that rule, or
		// the loader admits a silent no-op the base deny-all then rejects.
		{"bare wildcard, non-443", WebSocketGrant{Host: "sub.wild.com", Port: 8443, PathPrefix: "/"}, []string{"not covered", "explicit"}, nil},
		// Wildcard apex AND a port mismatch: both reasons must be named, so
		// the hint cannot send the operator down an apex-only fix.
		{"wildcard apex plus port", WebSocketGrant{Host: "wild.com", Port: 8443, PathPrefix: "/"}, []string{"does not cover its apex", "explicit"}, nil},
	}
	for _, tc := range cases {
		_, err := ValidateWebSocketGrants([]WebSocketGrant{tc.g}, allow)
		if err == nil {
			t.Errorf("%s: must error", tc.name)
			continue
		}
		for _, want := range tc.want {
			if !strings.Contains(err.Error(), want) {
				t.Errorf("%s: got %v, want error containing %q", tc.name, err, want)
			}
		}
		for _, bad := range tc.notWant {
			if strings.Contains(err.Error(), bad) {
				t.Errorf("%s: got %v, must NOT contain %q", tc.name, err, bad)
			}
		}
	}
	// The bare wildcard DOES cover a 443 grant on a subdomain (the normal
	// case) — the port rule must not over-narrow.
	if _, err := ValidateWebSocketGrants([]WebSocketGrant{
		{Host: "sub.wild.com", Port: 443, PathPrefix: "/socket"},
	}, allow); err != nil {
		t.Errorf("bare wildcard must cover a 443 subdomain grant: %v", err)
	}
}

func TestValidateWebSocketGrantsDedupSort(t *testing.T) {
	allow := map[string][]string{"ws": {"z.example.com", "a.example.com", "a.example.com:8443"}}
	got, err := ValidateWebSocketGrants([]WebSocketGrant{
		{Host: "z.example.com", PathPrefix: "/z"},
		{Host: "a.example.com", PathPrefix: "/a", Subprotocols: []string{"p2", "p1"}},
		{Host: "a.example.com", Port: 8443, PathPrefix: "/b"},
		{Host: "z.example.com", PathPrefix: "/z"}, // exact duplicate
	}, allow)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 3 {
		t.Fatalf("grants = %+v, want 3 after dedup", got)
	}
	if got[0].Host != "a.example.com" || got[0].Port != 443 || got[0].PathPrefix != "/a" {
		t.Errorf("sort[0] = %+v, want a.example.com:443 /a", got[0])
	}
	if got[1].Host != "a.example.com" || got[1].Port != 8443 {
		t.Errorf("sort[1] = %+v, want a.example.com:8443", got[1])
	}
	if got[2].Host != "z.example.com" {
		t.Errorf("sort[2] = %+v, want z.example.com", got[2])
	}
}

func TestLoadProfileWebSocketAllow(t *testing.T) {
	root := t.TempDir()
	writeProfile(t, root, "ws", `{
		"networkAllow": {"realtime": ["ws.example.com", "api.example.com:8443"]},
		"webSocketAllow": [
			{"host": "ws.example.com", "pathPrefix": "/v1/stream", "subprotocols": ["json"]},
			{"host": "api.example.com", "port": 8443, "pathPrefix": "/"}
		]
	}`, "")
	p, err := Load(root, "ws")
	if err != nil {
		t.Fatal(err)
	}
	if len(p.WebSocketAllow) != 2 {
		t.Fatalf("webSocketAllow = %+v, want 2", p.WebSocketAllow)
	}
	// deterministic host/port/path order: api.example.com before ws.example.com
	if p.WebSocketAllow[0].Host != "api.example.com" || p.WebSocketAllow[0].Port != 8443 {
		t.Errorf("grants[0] = %+v, want api.example.com:8443", p.WebSocketAllow[0])
	}
	if p.WebSocketAllow[1].Host != "ws.example.com" || p.WebSocketAllow[1].Port != 443 ||
		p.WebSocketAllow[1].PathPrefix != "/v1/stream" || len(p.WebSocketAllow[1].Subprotocols) != 1 {
		t.Errorf("grants[1] = %+v", p.WebSocketAllow[1])
	}
}

func TestLoadProfileWebSocketAllowUncovered(t *testing.T) {
	root := t.TempDir()
	writeProfile(t, root, "badws", `{
		"networkAllow": {"realtime": ["ws.example.com"]},
		"webSocketAllow": [{"host": "other.example.com", "pathPrefix": "/"}]
	}`, "")
	if _, err := Load(root, "badws"); err == nil || !strings.Contains(err.Error(), "not covered") {
		t.Errorf("uncovered grant must fail loudly, got %v", err)
	}
}

func TestLoadProfileWebSocketAllowAbsent(t *testing.T) {
	root := t.TempDir()
	writeProfile(t, root, "nows", `{"networkAllow": {"realtime": ["ws.example.com"]}}`, "")
	p, err := Load(root, "nows")
	if err != nil {
		t.Fatal(err)
	}
	if p.WebSocketAllow == nil || len(p.WebSocketAllow) != 0 {
		t.Errorf("absent webSocketAllow = %#v, want non-nil empty", p.WebSocketAllow)
	}
}
