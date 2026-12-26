package web

import (
	"crypto/ed25519"
	"encoding/base64"
	"encoding/json"
	"errors"
	"html/template"
	"log"
	"net/http"
	"os"
	"strings"
	"time"

	qrcode "github.com/skip2/go-qrcode"

	"github.com/cqiot/cqlan/internal/config"
	"github.com/cqiot/cqlan/internal/invite"
	"github.com/cqiot/cqlan/internal/state"
	"github.com/cqiot/cqlan/internal/sub"
)

const (
	activationTTL = 7 * 24 * time.Hour
	claimTTL      = 24 * time.Hour
)

func portalBase(c *config.Config) string {
	if b := strings.TrimRight(c.PortalURL, "/"); b != "" {
		return b
	}
	return "http://" + c.Portal.Listen
}

// siteInvite builds the invite for a gateway client. For unbound sites it
// includes a one-time activation token + URL; bound sites get bound=true and an
// invite without activation fields (admins must unbind first to move devices).
func (s *Server) siteInvite(c *config.Config, site config.Site) (inv invite.Invite, bound bool, err error) {
	key, rerr := readFileTrim(site.KeyFile)
	if rerr != nil {
		return inv, false, rerr
	}
	inv = invite.FromSite(c, site, key)
	if s.st.SiteBound(site.Name) {
		return inv, true, nil
	}
	tok, terr := s.st.EnsureActivationToken(site.Name, activationTTL)
	if terr != nil {
		return inv, false, terr
	}
	inv.ActivationURL = portalBase(c) + "/api/activate"
	inv.ActivationToken = tok
	if rtok, rterr := s.st.EnsureSiteToken(site.Name); rterr == nil && rtok != "" {
		inv.RoutesURL = portalBase(c) + "/api/routes/" + rtok
	}
	return inv, false, nil
}

func readFileTrim(path string) (string, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return "", err
	}
	return strings.TrimSpace(string(b)), nil
}

// handleActivate is the public one-time device activation endpoint.
// POST {"token":"...","pubkey":"<base64 raw ed25519 pubkey>"}
func (s *Server) handleActivate(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		w.Header().Set("Allow", "POST")
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	defer r.Body.Close()
	var body struct {
		Token  string `json:"token"`
		PubKey string `json:"pubkey"`
	}
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, 8<<10))
	if err := dec.Decode(&body); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": "bad json"})
		return
	}
	raw, err := base64.RawStdEncoding.DecodeString(strings.TrimSpace(body.PubKey))
	if err != nil || len(raw) != ed25519.PublicKeySize {
		writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": "pubkey must be base64url ed25519 public key"})
		return
	}
	pub := base64.RawStdEncoding.EncodeToString(raw)
	site, err := s.st.ActivateDevice(strings.TrimSpace(body.Token), pub)
	if err != nil {
		writeJSON(w, http.StatusForbidden, map[string]any{"ok": false, "error": "activation token invalid, expired or already used"})
		return
	}
	log.Printf("device activated: site=%s ip=%s", site, clientIP(r))
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "site": site, "binding": "ed25519"})
}

// ---------- one-time claim links for personal clients ----------

type claimPage struct {
	Brand      string
	Mode       string // confirm | result | error
	Title      string
	Message    string
	UserName   string
	SubURL     string
	InstallURL template.URL
	QRData     template.URL
	Expires    string
	PortalURL  string
}

func (s *Server) handleClaim(w http.ResponseWriter, r *http.Request) {
	cfg := s.current()
	token := strings.Trim(strings.TrimPrefix(r.URL.Path, "/claim/"), "/")
	renderErr := func(code int, msg string) {
		s.renderClaim(w, code, claimPage{Brand: cfg.Branding.Name, Mode: "error", Title: "链接无法使用", Message: msg, PortalURL: portalBase(cfg)})
	}
	if token == "" || strings.Contains(token, "/") {
		renderErr(http.StatusNotFound, "领取链接无效。")
		return
	}
	if r.Method != http.MethodGet && r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	if r.Method == http.MethodGet {
		user, err := s.st.PeekUserClaim(token)
		if err != nil {
			if errors.Is(err, state.ErrClaimUsed) {
				renderErr(http.StatusGone, "该领取链接已经被使用过了。如仍需接入，请联系管理员重新生成。")
			} else {
				renderErr(http.StatusGone, "领取链接无效或已过期，请联系管理员重新生成。")
			}
			return
		}
		s.renderClaim(w, http.StatusOK, claimPage{
			Brand: cfg.Branding.Name, Mode: "confirm", Title: "领取你的连接信息",
			Message:  "此链接只能领取一次，领取后请勿转发。点击下方按钮查看订阅二维码和链接。",
			UserName: user, PortalURL: portalBase(cfg),
		})
		return
	}
	// POST: consume the claim exactly once.
	user, err := s.st.ConsumeUserClaim(token, clientIP(r))
	if err != nil {
		if errors.Is(err, state.ErrClaimUsed) {
			renderErr(http.StatusGone, "该领取链接已经被使用过了。如仍需接入，请联系管理员重新生成。")
		} else {
			renderErr(http.StatusGone, "领取链接无效或已过期，请联系管理员重新生成。")
		}
		return
	}
	u := cfg.UserByName(user)
	if u == nil {
		renderErr(http.StatusNotFound, "该客户端已被删除，请联系管理员。")
		return
	}
	if ok, _ := config.UserActive(*u, time.Now()); !ok {
		renderErr(http.StatusForbidden, "该客户端当前不可用（已停用或已过期），请联系管理员。")
		return
	}
	install := sub.InstallURL(portalBase(cfg), cfg, *u)
	subURL := sub.SubscriptionURL(portalBase(cfg), u.Token)
	var qr template.URL
	if png, qerr := qrcode.Encode(install, qrcode.Medium, 512); qerr == nil {
		qr = template.URL("data:image/png;base64," + base64.StdEncoding.EncodeToString(png))
	}
	log.Printf("claim used: user=%s ip=%s", user, clientIP(r))
	s.renderClaim(w, http.StatusOK, claimPage{
		Brand: cfg.Branding.Name, Mode: "result", Title: "连接信息已生成",
		Message:  "请用手机 / 电脑上的 Karing 扫码或点击「一键导入 Karing」。此页面不会再次显示，请勿转发连接信息。",
		UserName: user, SubURL: subURL, InstallURL: template.URL(install), QRData: qr,
		Expires: sub.ExpiresText(*u), PortalURL: portalBase(cfg),
	})
}

func (s *Server) renderClaim(w http.ResponseWriter, code int, data claimPage) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(code)
	if err := claimTmpl.Execute(w, data); err != nil {
		log.Printf("claim template: %v", err)
	}
}
