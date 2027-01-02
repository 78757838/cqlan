package web

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/cqiot/cqlan/internal/config"
)

func TestParsePingOutput(t *testing.T) {
	cases := []struct {
		name       string
		out        string
		err        error
		wantOnline bool
		wantRTT    float64
		wantLoss   float64
	}{
		{"ok", "PING 100.100.100.10 (100.100.100.10) 56(84) bytes of data.\n64 bytes from 100.100.100.10: icmp_seq=1 ttl=64 time=5.13 ms\n\n--- 100.100.100.10 ping statistics ---\n1 packets transmitted, 1 received, 0% packet loss, time 0ms\nrtt min/avg/max/mdev = 5.130/5.130/5.130/0.000 ms", nil, true, 5.13, 0},
		{"loss", "PING 100.100.100.12 (100.100.100.12) 56(84) bytes of data.\n\n--- 100.100.100.12 ping statistics ---\n1 packets transmitted, 0 received, 100% packet loss, time 0ms", errors.New("exit status 1"), false, 0, 100},
		{"empty", "", errors.New("timeout"), false, 0, 100},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got := parsePingOutput(c.out, c.err)
			if got.online != c.wantOnline || got.rtt != c.wantRTT || got.loss != c.wantLoss {
				t.Fatalf("parsePingOutput = %+v, want online=%v rtt=%v loss=%v", got, c.wantOnline, c.wantRTT, c.wantLoss)
			}
		})
	}
}

func TestAdminOverviewRequiresSession(t *testing.T) {
	e := newAdminEnv(t)
	resp, err := e.client.Get(e.ts.URL + "/admin/api/overview")
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 || resp.Request.URL.Path != "/admin/login" {
		t.Fatalf("unauthenticated overview should redirect to login, got %d %s", resp.StatusCode, resp.Request.URL.Path)
	}
}

func TestAdminOverviewAPI(t *testing.T) {
	e := newAdminEnv(t)
	e.login(t)
	resp, err := e.client.Get(e.ts.URL + "/admin/api/overview")
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		t.Fatalf("overview status = %d", resp.StatusCode)
	}
	var d overviewData
	if err := json.NewDecoder(resp.Body).Decode(&d); err != nil {
		t.Fatal(err)
	}
	if d.Server.Version != Version || d.Server.Users != 1 || d.Server.Sites != 1 {
		t.Fatalf("server info mismatch: %+v", d.Server)
	}
	if len(d.Sites) != 1 || d.Sites[0].Name != "home" || d.Sites[0].TunnelIP != "100.100.100.10" {
		t.Fatalf("site info mismatch: %+v", d.Sites)
	}
	if len(d.Users) != 1 || d.Users[0].Name != "alice" {
		t.Fatalf("user info mismatch: %+v", d.Users)
	}
	if d.CSRF == "" || len(d.Server.Services) == 0 {
		t.Fatalf("missing csrf or service states: %+v", d)
	}
}

func TestAdminRestartCSRFAndDispatch(t *testing.T) {
	e := newAdminEnv(t)
	e.login(t)
	csrf := e.csrf(t)

	// No token -> 403.
	resp, err := e.client.Post(e.ts.URL+"/admin/api/restart", "application/x-www-form-urlencoded", strings.NewReader("csrf="))
	if err != nil {
		t.Fatal(err)
	}
	io.Copy(io.Discard, resp.Body)
	resp.Body.Close()
	if resp.StatusCode != http.StatusForbidden {
		t.Fatalf("restart without csrf = %d, want 403", resp.StatusCode)
	}

	// Replace the actual restart with a probe so the test never touches a service manager.
	called := make(chan string, 1)
	old := restartService
	restartService = func(_ *config.Config, unit string) error {
		called <- unit
		return nil
	}
	defer func() { restartService = old }()

	req, _ := http.NewRequest(http.MethodPost, e.ts.URL+"/admin/api/restart", strings.NewReader("csrf="))
	req.Header.Set("X-CSRF-Token", csrf)
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	resp, err = e.client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		b, _ := io.ReadAll(resp.Body)
		t.Fatalf("restart status = %d body=%s", resp.StatusCode, b)
	}
	var out map[string]any
	if err := json.NewDecoder(resp.Body).Decode(&out); err != nil || out["ok"] != true {
		t.Fatalf("restart response = %+v err=%v", out, err)
	}
	select {
	case unit := <-called:
		if unit != "cqlan" {
			t.Fatalf("restart unit = %q", unit)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("restart was not dispatched")
	}
}
