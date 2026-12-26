package state

import (
	"path/filepath"
	"testing"
	"time"
)

func TestDeviceBindingLifecycle(t *testing.T) {
	st, err := New(filepath.Join(t.TempDir(), "state.json"))
	if err != nil {
		t.Fatal(err)
	}
	if st.SiteBound("home") {
		t.Fatal("new site must be unbound")
	}
	tok1, err := st.EnsureActivationToken("home", time.Hour)
	if err != nil || len(tok1) < 16 {
		t.Fatalf("token1: %q %v", tok1, err)
	}
	tok1b, _ := st.EnsureActivationToken("home", time.Hour)
	if tok1b != tok1 {
		t.Fatal("pending activation token should be stable until consumed/expired")
	}
	if _, err := st.ActivateDevice("wrong-token", "pubA"); err == nil {
		t.Fatal("wrong token must fail")
	}
	site, err := st.ActivateDevice(tok1, "pubA")
	if err != nil || site != "home" {
		t.Fatalf("activate: %q %v", site, err)
	}
	if !st.SiteBound("home") || st.Device("home").PubKey != "pubA" || st.Device("home").BoundAt == "" {
		t.Fatalf("unexpected device: %+v", st.Device("home"))
	}
	// token consumed: another device cannot reuse it
	if _, err := st.ActivateDevice(tok1, "pubB"); err == nil {
		t.Fatal("consumed token must be rejected")
	}
	if _, err := st.EnsureActivationToken("home", time.Hour); err != ErrSiteBound {
		t.Fatalf("bound site token issue = %v, want ErrSiteBound", err)
	}
	// admin reset: old key removed, new token works once
	tok2, err := st.ResetSiteDevice("home", time.Hour)
	if err != nil || tok2 == tok1 || st.SiteBound("home") {
		t.Fatalf("reset: %q %v bound=%v", tok2, err, st.SiteBound("home"))
	}
	if _, err := st.ActivateDevice(tok1, "pubB"); err == nil {
		t.Fatal("old token after reset must fail")
	}
	if site, err := st.ActivateDevice(tok2, "pubB"); err != nil || site != "home" {
		t.Fatalf("activate after reset: %v", err)
	}
	// persists across reload
	st2, err := New(filepath.Join(filepath.Dir(st.path), "state.json"))
	if err != nil {
		t.Fatal(err)
	}
	if st2.Device("home").PubKey != "pubB" {
		t.Fatalf("binding not persisted: %+v", st2.Device("home"))
	}
}

func TestUserClaimLifecycle(t *testing.T) {
	st, err := New(filepath.Join(t.TempDir(), "state.json"))
	if err != nil {
		t.Fatal(err)
	}
	tok, err := st.NewUserClaim("alice", time.Hour)
	if err != nil || len(tok) < 16 {
		t.Fatalf("claim token: %q %v", tok, err)
	}
	u, err := st.PeekUserClaim(tok)
	if err != nil || u != "alice" {
		t.Fatalf("peek: %q %v", u, err)
	}
	if _, err := st.PeekUserClaim("bogus"); err == nil {
		t.Fatal("bogus token must fail")
	}
	u, err = st.ConsumeUserClaim(tok, "1.2.3.4")
	if err != nil || u != "alice" {
		t.Fatalf("consume: %q %v", u, err)
	}
	info := st.UserClaimInfo("alice")
	if info.UsedAt == "" || info.UsedIP != "1.2.3.4" {
		t.Fatalf("claim info: %+v", info)
	}
	if _, err := st.PeekUserClaim(tok); err != ErrClaimUsed {
		t.Fatalf("peek after use = %v, want ErrClaimUsed", err)
	}
	if _, err := st.ConsumeUserClaim(tok, "5.6.7.8"); err != ErrClaimUsed {
		t.Fatalf("second consume = %v, want ErrClaimUsed", err)
	}
	// regenerating replaces the previous token
	tok2, _ := st.NewUserClaim("alice", time.Hour)
	if tok2 == tok {
		t.Fatal("regenerated claim token should differ")
	}
	if _, err := st.ConsumeUserClaim(tok2, "5.6.7.8"); err != nil {
		t.Fatalf("new token should work: %v", err)
	}
	// expired token rejected
	tok3, _ := st.NewUserClaim("alice", -time.Second)
	if _, err := st.PeekUserClaim(tok3); err != ErrClaimInvalid {
		t.Fatalf("expired peek = %v", err)
	}
}
