//go:build windows

package winclient

import (
	"context"
	"crypto/sha256"
	"crypto/subtle"
	_ "embed"
	"encoding/json"
	"net"
	"net/http"
	"strings"
	"time"
)

//go:embed web.html
var webHTML string

func (d *Daemon) startWeb() error {
	d.mu.RLock()
	listen := d.cfg.Web.Listen
	d.mu.RUnlock()
	if listen == "" {
		listen = DefaultWebListen
	}
	ln, err := net.Listen("tcp", listen)
	if err != nil {
		return err
	}
	d.webSrv = &http.Server{Handler: d.authWrap(http.HandlerFunc(d.serveHTTP)), ReadHeaderTimeout: 10 * time.Second}
	go func() {
		_ = d.webSrv.Serve(ln)
	}()
	d.logs.Add("状态页已监听 http://" + listen + "/")
	return nil
}

func (d *Daemon) stopWeb() error {
	if d.webSrv != nil {
		ctx, cancel := context.WithTimeout(context.Background(), time.Second)
		defer cancel()
		return d.webSrv.Shutdown(ctx)
	}
	return nil
}

func (d *Daemon) authWrap(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		d.mu.RLock()
		pass := d.cfg.Web.Password
		d.mu.RUnlock()
		if pass != "" {
			u, p, ok := r.BasicAuth()
			uh := sha256.Sum256([]byte(u))
			ph := sha256.Sum256([]byte(p))
			eu := sha256.Sum256([]byte("admin"))
			ep := sha256.Sum256([]byte(pass))
			if !ok || subtle.ConstantTimeCompare(uh[:], eu[:]) != 1 || subtle.ConstantTimeCompare(ph[:], ep[:]) != 1 {
				w.Header().Set("WWW-Authenticate", `Basic realm="CQ-LAN Gateway", charset="UTF-8"`)
				http.Error(w, "authentication required", http.StatusUnauthorized)
				return
			}
		}
		next.ServeHTTP(w, r)
	})
}

func writeJSON(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(v)
}

func checkCSRF(w http.ResponseWriter, r *http.Request) bool {
	if r.Header.Get("X-CQGW-Request") != "1" {
		writeJSON(w, http.StatusForbidden, map[string]any{"ok": false, "error": "missing X-CQGW-Request header"})
		return false
	}
	return true
}

func hostAllowed(r *http.Request) bool {
	h := r.RemoteAddr
	host, _, err := net.SplitHostPort(h)
	if err != nil {
		host = h
	}
	ip := net.ParseIP(host)
	if ip == nil {
		return false
	}
	return ip.IsLoopback() || ip.IsPrivate()
}

func (d *Daemon) serveHTTP(w http.ResponseWriter, r *http.Request) {
	if !hostAllowed(r) {
		http.Error(w, "forbidden", http.StatusForbidden)
		return
	}
	switch r.URL.Path {
	case "/", "/index.html":
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.Header().Set("Cache-Control", "no-store")
		_, _ = w.Write([]byte(webHTML))
	case "/api/status":
		writeJSON(w, http.StatusOK, d.StatusSnapshot())
	case "/api/logs":
		writeJSON(w, http.StatusOK, map[string]any{"lines": d.logs.Tail(200)})
	case "/api/config":
		if r.Method == http.MethodGet {
			writeJSON(w, http.StatusOK, d.PublicConfig())
			return
		}
		if r.Method != http.MethodPost {
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
			return
		}
		if !checkCSRF(w, r) {
			return
		}
		var f configForm
		if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 64<<10)).Decode(&f); err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": "bad json: " + err.Error()})
			return
		}
		changed, identity, err := d.UpdateConfigEx(f)
		if err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": err.Error()})
			return
		}
		msg := "已保存并应用"
		if identity {
			msg = "已保存（连接参数变更需重启客户端生效）"
		}
		writeJSON(w, http.StatusOK, map[string]any{"ok": true, "changed": changed, "message": msg})
	case "/api/import":
		if r.Method != http.MethodPost {
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
			return
		}
		if !checkCSRF(w, r) {
			return
		}
		var req struct {
			Link   string `json:"link"`
			Invite string `json:"invite"`
		}
		if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 64<<10)).Decode(&req); err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": "bad json: " + err.Error()})
			return
		}
		msg, err := d.ImportInviteLink(req.Link, req.Invite)
		if err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": err.Error()})
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"ok": true, "message": msg})
	case "/api/resync":
		if r.Method != http.MethodPost {
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
			return
		}
		if !checkCSRF(w, r) {
			return
		}
		select {
		case d.resyncCh <- struct{}{}:
		default:
		}
		writeJSON(w, http.StatusOK, map[string]any{"ok": true, "message": "已触发路由同步"})
	case "/api/diagnostics":
		w.Header().Set("Content-Type", "application/json; charset=utf-8")
		w.Header().Set("Content-Disposition", "attachment; filename=cqlan-gateway-diagnostics.json")
		_ = json.NewEncoder(w).Encode(d.Diagnostics())
	default:
		http.NotFound(w, r)
	}
}

var _ = strings.TrimSpace
