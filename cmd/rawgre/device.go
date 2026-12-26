//go:build linux

package main

import (
	"bytes"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// loadOrCreateDeviceKey loads the device's Ed25519 private key, generating and
// persisting a new one on first run. The private key never leaves the device.
func loadOrCreateDeviceKey(path string) (ed25519.PrivateKey, error) {
	b, err := os.ReadFile(path)
	if err == nil {
		s := strings.TrimSpace(string(b))
		for _, dec := range []func(string) ([]byte, error){
			base64.StdEncoding.DecodeString,
			base64.RawStdEncoding.DecodeString,
			hex.DecodeString,
		} {
			if raw, derr := dec(s); derr == nil && len(raw) == ed25519.PrivateKeySize {
				return ed25519.PrivateKey(raw), nil
			}
		}
		return nil, fmt.Errorf("bad device key file %s", path)
	}
	if !os.IsNotExist(err) {
		return nil, err
	}
	_, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		return nil, err
	}
	if dir := filepath.Dir(path); dir != "" && dir != "." {
		_ = os.MkdirAll(dir, 0o700)
	}
	if err := os.WriteFile(path, []byte(base64.StdEncoding.EncodeToString(priv)+"\n"), 0o600); err != nil {
		return nil, err
	}
	return priv, nil
}

// activateDevice performs the one-time device activation: the one-time token
// plus this device's public key are posted to the cqlan server, which binds the
// site to this device. A marker file prevents repeated attempts afterwards.
func activateDevice(url, token string, priv ed25519.PrivateKey, keyPath string) error {
	marker := keyPath + ".activated"
	if _, err := os.Stat(marker); err == nil {
		return nil
	}
	pub := base64.RawStdEncoding.EncodeToString(priv.Public().(ed25519.PublicKey))
	body, _ := json.Marshal(map[string]string{"token": token, "pubkey": pub})
	cli := &http.Client{Timeout: 10 * time.Second}
	resp, err := cli.Post(url, "application/json", bytes.NewReader(body))
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	rb, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(rb)))
	}
	_ = os.WriteFile(marker, []byte(time.Now().Format(time.RFC3339)+"\n"), 0o600)
	return nil
}

// clientAuthLoop periodically requests a device-binding challenge. For bound
// sites the server answers with RGA1 (challenge); the receive loop signs it and
// replies with RGA2. Unbound/legacy servers reply RGA3 or ignore the request.
func clientAuthLoop(rawFD int, priv ed25519.PrivateKey) {
	send := func() {
		src := srcIP.Load()
		dst := peerIP.Load()
		if src == 0 || dst == 0 {
			return
		}
		if err := sendSealedWith(rawFD, gcm, src, dst, magicAuthReq, []byte("AUTH")); err != nil && *verbose {
			log.Printf("auth request: %v", err)
		}
	}
	time.Sleep(1 * time.Second)
	send()
	time.Sleep(2 * time.Second)
	send()
	time.Sleep(3 * time.Second)
	send()
	tick := time.NewTicker(10 * time.Second)
	defer tick.Stop()
	for range tick.C {
		send()
	}
}

// sendAuthResponse signs the server challenge with the device key.
func sendAuthResponse(rawFD int, src, dst uint32, priv ed25519.PrivateKey, challenge []byte) {
	if len(priv) != ed25519.PrivateKeySize || len(challenge) == 0 {
		return
	}
	sig := ed25519.Sign(priv, challenge)
	if err := sendSealedWith(rawFD, gcm, src, dst, magicAuthResp, sig); err != nil && *verbose {
		log.Printf("auth response: %v", err)
	}
}
