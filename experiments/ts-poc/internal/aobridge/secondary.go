package aobridge

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"regexp"
	"time"
)

var hostID = regexp.MustCompile(`^[!-~]{1,256}$`)

func ValidID(id string) bool {
	return id != "local" && hostID.MatchString(id)
}

// Secondary connects only to host IPv4 loopback. Probe and forward on the
// same socket so a replaced SSH -L listener cannot swap in the primary
// between verification and use. Never send a bearer during these checks.
func Secondary(ctx context.Context, port int, expected string) (net.Conn, string, error) {
	if port < 1 || port > 65535 {
		return nil, "", errors.New("expected a loopback port in 1..65535")
	}
	ctx, cancel := context.WithTimeout(ctx, 6*time.Second)
	defer cancel()
	addr := fmt.Sprintf("127.0.0.1:%d", port)
	c, err := (&net.Dialer{}).DialContext(ctx, "tcp4", addr)
	if err != nil {
		return nil, "", errors.New("AO loopback port unavailable")
	}
	stop := context.AfterFunc(ctx, func() { c.Close() })
	defer stop()
	deadline, _ := ctx.Deadline()
	r := bufio.NewReader(io.LimitReader(c, 64<<10))
	check := func(path string, status int, v any) bool {
		if _, err := fmt.Fprintf(c, "GET %s HTTP/1.1\r\nHost: %s\r\nAccept: application/json\r\n\r\n", path, addr); err != nil {
			return false
		}
		resp, err := http.ReadResponse(r, &http.Request{Method: http.MethodGet})
		if err != nil {
			return false
		}
		defer resp.Body.Close()
		if resp.StatusCode != status || resp.Close {
			return false
		}
		body, err := io.ReadAll(resp.Body)
		return err == nil && r.Buffered() == 0 && json.Unmarshal(body, v) == nil
	}
	var identity struct {
		ID      string `json:"hostId"`
		Version int    `json:"apiVersion"`
	}
	var challenge struct {
		Code string `json:"code"`
	}
	if c.SetDeadline(deadline) != nil || !check("/api/v1/identity", http.StatusOK, &identity) || identity.Version != 1 || !ValidID(identity.ID) || expected != "" && identity.ID != expected {
		c.Close()
		return nil, "", errors.New("AO identity or API version mismatch")
	}
	if !check("/healthz", http.StatusUnauthorized, &challenge) || challenge.Code != "BAD_PASSWORD" || c.SetDeadline(time.Time{}) != nil {
		c.Close()
		return nil, "", errors.New("AO authenticated secondary required")
	}
	return c, identity.ID, nil
}

// Handler acknowledges only the pinned secondary. The guest has no
// mechanism to request another port, address or host ID.
func Handler(port int, id string) func(context.Context, net.Conn) {
	return func(ctx context.Context, guest net.Conn) {
		if !ValidID(id) {
			return
		}
		daemon, _, err := Secondary(ctx, port, id)
		if err != nil {
			return
		}
		defer daemon.Close()
		if _, err := io.WriteString(guest, ready); err != nil {
			return
		}
		Forward(ctx, guest, daemon)
	}
}
