package web

import (
	"crypto/ed25519"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"io"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/cqiot/cqlan/internal/config"
)

func rawPub(t *testing.T) (priv ed25519.PrivateKey, pubB64 string) {
	t.Helper()
	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	return priv, base64.RawStdEncoding.EncodeToString(pub)
}

func TestActivateEndpoint(t *testing.T) {
	e := newAdminEnv(t)
	h := e.webHandler()
	pub := "8.8.8.8:40000"

	// create activation token through state (normally done when admin opens the invite)
	tok, err := e.st.EnsureActivationToken("home", time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	_, pub1 := rawPub(t)
	post := func(pk string, token string) *httptestRecorder {
		body, _ := json.Marshal(map[string]string{"token": token, "pubkey": pk})
		req := newTestRequest("POST", "/api/activate", strings.NewReader(string(body)), pub)
		req.Header.Set("Content-Type", "application/json")
		rec := newRecorder()
		h.ServeHTTP(rec, req)
		return rec
	}
	// invalid pubkey -> 400
	if rec := post("not-base64!!", tok); rec.Code != 400 {
		t.Fatalf("bad pubkey = %d", rec.Code)
	}
	// wrong token -> 403
	_, pubX := rawPub(t)
	if rec := post(pubX, "wrong-token-00000000"); rec.Code != 403 {
		t.Fatalf("wrong token = %d", rec.Code)
	}
	// correct token -> 200 and site bound to pub1
	rec := post(pub1, tok)
	if rec.Code != 200 || !strings.Contains(rec.Body.String(), `"ok":true`) || !strings.Contains(rec.Body.String(), `"site":"home"`) {
		t.Fatalf("activate = %d %s", rec.Code, rec.Body.String())
	}
	if e.st.Device("home").PubKey != pub1 {
		t.Fatalf("pubkey not bound: %+v", e.st.Device("home"))
	}
	// same token reused by a second device -> refused
	_, pub2 := rawPub(t)
	if rec := post(pub2, tok); rec.Code != 403 {
		t.Fatalf("reused token = %d %s", rec.Code, rec.Body.String())
	}
	if e.st.Device("home").PubKey != pub1 {
		t.Fatal("binding must not change on failed activation")
	}
}

func TestAdminSiteBindingLifecycle(t *testing.T) {
	e := newAdminEnv(t)
	e.login(t)
	csrf := e.csrf(t)

	// Unbound site invite carries one-time activation fields.
	resp, err := e.client.Get(e.ts.URL + "/admin/site/home.cqlan")
	if err != nil {
		t.Fatal(err)
	}
	b, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != 200 {
		t.Fatalf("invite download = %d %s", resp.StatusCode, b)
	}
	var inv struct {
		ActivationURL   string `json:"activation_url"`
		ActivationToken string `json:"activation_token"`
	}
	if err := json.Unmarshal(b, &inv); err != nil {
		t.Fatal(err)
	}
	if !strings.HasSuffix(inv.ActivationURL, "/api/activate") || len(inv.ActivationToken) < 16 {
		t.Fatalf("invite missing activation fields: %+v", inv)
	}
	// Bound site hides invite & rejects downloads.
	_, pub1 := rawPub(t)
	if _, err := e.st.ActivateDevice(inv.ActivationToken, pub1); err != nil {
		t.Fatal(err)
	}
	resp, err = e.client.Get(e.ts.URL + "/admin/site/home.cqlan")
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusConflict {
		t.Fatalf("bound invite download = %d, want 409", resp.StatusCode)
	}
	// Admin page marks the site as bound and offers unbind.
	resp, _ = e.client.Get(e.ts.URL + "/admin")
	page, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if !strings.Contains(string(page), "已绑定设备") || !strings.Contains(string(page), "解绑设备") {
		t.Fatal("admin page should show bound state and unbind button")
	}
	// Unbind -> fresh token, invite available again, old key cannot reactivate.
	csrf = e.csrf(t)
	html := e.action(t, csrf, url.Values{"op": {"site.unbind"}, "name": {"home"}})
	if !strings.Contains(html, "已解绑") {
		t.Fatalf("unbind flash missing: %s", html)
	}
	if e.st.SiteBound("home") {
		t.Fatal("site should be unbound")
	}
	_, pub2 := rawPub(t)
	if _, err := e.st.ActivateDevice(inv.ActivationToken, pub2); err == nil {
		t.Fatal("old activation token must not work after unbind")
	}
}

func TestAdminUserClaimFlow(t *testing.T) {
	e := newAdminEnv(t)
	e.login(t)
	csrf := e.csrf(t)
	html := e.action(t, csrf, url.Values{"op": {"user.claim"}, "name": {"alice"}})
	if !strings.Contains(html, "一次性领取链接") {
		t.Fatalf("claim flash missing")
	}
	claim := e.st.UserClaimInfo("alice")
	if len(claim.Token) < 16 || claim.UsedAt != "" {
		t.Fatalf("claim not created: %+v", claim)
	}
	h := e.webHandler()
	pub := "8.8.8.8:40000"
	// GET confirm page: no subscription info yet, only the claim button.
	req := newTestRequest("GET", "/claim/"+claim.Token, nil, pub)
	rec := newRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != 200 || !strings.Contains(rec.Body.String(), "领取连接信息") {
		t.Fatalf("claim confirm = %d", rec.Code)
	}
	if strings.Contains(rec.Body.String(), "karing://install-config") || strings.Contains(rec.Body.String(), "tok-alice") {
		t.Fatal("confirm page must not expose connection info before claiming")
	}
	if e.st.UserClaimInfo("alice").UsedAt != "" {
		t.Fatal("GET must not consume the claim")
	}
	// POST consumes and returns connection info exactly once.
	req = newTestRequest("POST", "/claim/"+claim.Token, strings.NewReader(""), pub)
	rec = newRecorder()
	h.ServeHTTP(rec, req)
	body := rec.Body.String()
	if rec.Code != 200 || !strings.Contains(body, "karing://") || !strings.Contains(body, "tok-alice-0123456789abcdef") {
		t.Fatalf("claim result = %d", rec.Code)
	}
	if e.st.UserClaimInfo("alice").UsedIP != "8.8.8.8" {
		t.Fatalf("claim used ip: %+v", e.st.UserClaimInfo("alice"))
	}
	// Second attempt (GET or POST) is rejected with 410.
	for _, method := range []string{"GET", "POST"} {
		req = newTestRequest(method, "/claim/"+claim.Token, strings.NewReader(""), pub)
		rec = newRecorder()
		h.ServeHTTP(rec, req)
		if rec.Code != http.StatusGone || !strings.Contains(rec.Body.String(), "已经被使用") {
			t.Fatalf("%s after use = %d", method, rec.Code)
		}
	}
	// Original device subscription keeps working for Karing auto-update.
	cfg, _ := config.Load(e.cfgPath)
	respSub, err := http.Get(e.ts.URL + "/sub/" + cfg.UserByName("alice").Token)
	if err != nil || respSub.StatusCode != 200 {
		t.Fatalf("subscription after claim = %v %v", respSub, err)
	}
	respSub.Body.Close()
	// Expired/invalid claim -> 410/404
	req = newTestRequest("GET", "/claim/invalid-token", nil, pub)
	rec = newRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusGone && rec.Code != http.StatusNotFound {
		t.Fatalf("invalid claim = %d", rec.Code)
	}
}
