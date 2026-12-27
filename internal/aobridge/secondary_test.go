package aobridge

import (
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// The primary has the same identity as the secondary. Neither an identity
// response alone nor a generic password challenge authorizes a forward.
func TestRejectUnverifiedEndpoint(t *testing.T) {
	const id = `{"hostId":"alpha","apiVersion":1}`
	const denied = `{"code":"BAD_PASSWORD"}`
	for _, tc := range []struct {
		name      string
		identity  string
		status    int
		challenge string
	}{
		{"primary", id, 200, "ok"},
		{"different host", `{"hostId":"beta","apiVersion":1}`, 401, denied},
		{"different API", `{"hostId":"alpha","apiVersion":2}`, 401, denied},
		{"not a device challenge", id, 401, `{"code":"OTHER"}`},
		{"redirect", id, 302, denied},
		{"invalid body", id, 401, denied + denied},
		{"oversized probe", strings.Repeat(" ", 65536) + id, 401, denied},
		{"no keepalive", id, 401, denied},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Header.Get("Authorization") != "" || r.Method != "GET" {
					t.Error("client bytes reached an unverified endpoint")
				}
				switch r.RequestURI {
				case "/api/v1/identity":
					if tc.name == "no keepalive" {
						w.Header().Set("Connection", "close")
					}
					io.WriteString(w, tc.identity)
				case "/healthz":
					w.WriteHeader(tc.status)
					io.WriteString(w, tc.challenge)
				default:
					t.Errorf("unexpected request %s", r.RequestURI)
				}
			}))
			defer s.Close()
			port := s.Listener.Addr().(*net.TCPAddr).Port
			guest, host := net.Pipe()
			go func() {
				defer host.Close()
				Handler(port, "alpha")(t.Context(), host)
			}()
			defer guest.Close()
			go fmt.Fprint(guest, "POST /secret HTTP/1.1\r\nAuthorization: Bearer fixture\r\n\r\n")
			if n, _ := guest.Read(make([]byte, 1)); n != 0 {
				t.Error("bridge acknowledged an unverified endpoint")
			}
		})
	}
}

func TestPin(t *testing.T) {
	for _, id := range []string{"", "local", "alpha beta", "alpha\n", "älpha", strings.Repeat("a", 257)} {
		if ValidID(id) {
			t.Errorf("accepted %q", id)
		}
	}
	if !ValidID("test_1") || !ValidID(strings.Repeat("a", 256)) {
		t.Error("valid ID rejected")
	}
	for _, port := range []int{-1, 0, 65536} {
		if _, _, err := Secondary(t.Context(), port, ""); err == nil {
			t.Fatal("invalid port accepted")
		}
	}
}
