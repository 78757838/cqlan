package web

import (
	"crypto/hmac"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"fmt"
	"html/template"
	"log"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"

	qrcode "github.com/skip2/go-qrcode"

	"github.com/cqiot/cqlan/internal/apply"
	"github.com/cqiot/cqlan/internal/config"
	"github.com/cqiot/cqlan/internal/sub"
)

const (
	adminCookieName = "cqlan_admin"
	adminSessionTTL = 12 * time.Hour
)

var nameRe = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,31}$`)

// ---------- session / csrf ----------

func adminKey(c *config.Config) []byte {
	sum := sha256.Sum256([]byte("cqlan-admin-session|" + c.Portal.PasswordSHA256))
	return sum[:]
}

func adminSign(c *config.Config, msg string) string {
	mac := hmac.New(sha256.New, adminKey(c))
	mac.Write([]byte(msg))
	return hex.EncodeToString(mac.Sum(nil))
}

func (s *Server) newSessionCookie(c *config.Config, user string) *http.Cookie {
	exp := time.Now().Add(adminSessionTTL).Unix()
	msg := fmt.Sprintf("%s|%d", user, exp)
	val := url.QueryEscape(msg) + "|" + adminSign(c, msg)
	return &http.Cookie{
		Name:     adminCookieName,
		Value:    val,
		Path:     "/admin",
		HttpOnly: true,
		SameSite: http.SameSiteLaxMode,
		MaxAge:   int(adminSessionTTL.Seconds()),
	}
}

// sessionUser validates the admin session cookie and returns the user name.
func (s *Server) sessionUser(c *config.Config, r *http.Request) string {
	if c.Portal.PasswordSHA256 == "" {
		return ""
	}
	ck, err := r.Cookie(adminCookieName)
	if err != nil {
		return ""
	}
	parts := strings.SplitN(ck.Value, "|", 2)
	if len(parts) != 2 {
		return ""
	}
	msg, err := url.QueryUnescape(parts[0])
	if err != nil {
		return ""
	}
	if subtle.ConstantTimeCompare([]byte(parts[1]), []byte(adminSign(c, msg))) != 1 {
		return ""
	}
	mp := strings.Split(msg, "|")
	if len(mp) != 2 {
		return ""
	}
	exp, err := strconv.ParseInt(mp[1], 10, 64)
	if err != nil || time.Now().Unix() > exp {
		return ""
	}
	if mp[0] != c.Portal.Username {
		return ""
	}
	return mp[0]
}

func csrfFor(c *config.Config, r *http.Request) string {
	ck, err := r.Cookie(adminCookieName)
	if err != nil {
		return ""
	}
	sig := adminSign(c, "csrf|"+ck.Value)
	if len(sig) > 32 {
		sig = sig[:32]
	}
	return sig
}

func checkCSRF(c *config.Config, r *http.Request, formToken string) bool {
	want := csrfFor(c, r)
	if want == "" || formToken == "" {
		return false
	}
	return subtle.ConstantTimeCompare([]byte(want), []byte(formToken)) == 1
}

// ---------- routes ----------

func (s *Server) mountAdmin(mux *http.ServeMux) {
	mux.HandleFunc("/admin", s.handleAdmin)
	mux.HandleFunc("/admin/", s.handleAdminSub)
}

func (s *Server) handleAdmin(w http.ResponseWriter, r *http.Request) {
	c := s.current()
	if r.URL.Path != "/admin" {
		http.NotFound(w, r)
		return
	}
	if s.sessionUser(c, r) == "" {
		http.Redirect(w, r, "/admin/login", http.StatusFound)
		return
	}
	data := s.buildAdminData(c, r)
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	var buf strings.Builder
	if err := adminTmpl.Execute(&buf, data); err != nil {
		log.Printf("admin template: %v", err)
		http.Error(w, "template error", http.StatusInternalServerError)
		return
	}
	_, _ = w.Write([]byte(buf.String()))
}

func (s *Server) handleAdminSub(w http.ResponseWriter, r *http.Request) {
	path := strings.TrimPrefix(r.URL.Path, "/admin/")
	c := s.current()
	if strings.HasPrefix(path, "login") {
		s.handleAdminLogin(w, r)
		return
	}
	// Everything below needs a valid admin session.
	if s.sessionUser(c, r) == "" {
		if r.Method == http.MethodPost || strings.HasSuffix(path, ".png") || strings.HasSuffix(path, ".cqlan") {
			http.Error(w, "login required", http.StatusUnauthorized)
			return
		}
		http.Redirect(w, r, "/admin/login", http.StatusFound)
		return
	}
	switch {
	case path == "logout" && r.Method == http.MethodPost:
		http.SetCookie(w, &http.Cookie{Name: adminCookieName, Value: "", Path: "/admin", MaxAge: -1, HttpOnly: true, SameSite: http.SameSiteLaxMode})
		http.Redirect(w, r, "/admin/login", http.StatusFound)
	case path == "action" && r.Method == http.MethodPost:
		s.handleAdminAction(w, r, c)
	case path == "api/overview":
		s.handleAdminOverview(w, r, c)
	case path == "api/restart":
		s.handleAdminRestart(w, r, c)
	case strings.HasPrefix(path, "qr/"):
		s.handleAdminQR(w, r, c, strings.TrimPrefix(path, "qr/"))
	case strings.HasPrefix(path, "site/") && strings.HasSuffix(path, ".cqlan"):
		s.handleAdminInviteDownload(w, r, c, strings.TrimPrefix(path, "site/"))
	default:
		http.NotFound(w, r)
	}
}

func (s *Server) handleAdminLogin(w http.ResponseWriter, r *http.Request) {
	c := s.current()
	if c.Portal.PasswordSHA256 == "" {
		s.renderLogin(w, http.StatusOK, "尚未设置管理口令。请在服务器执行： cqlan portal set-password", "")
		return
	}
	if r.Method == http.MethodPost {
		_ = r.ParseForm()
		user := strings.TrimSpace(r.PostFormValue("username"))
		pass := r.PostFormValue("password")
		sum := sha256.Sum256([]byte(pass))
		userOK := subtle.ConstantTimeCompare([]byte(user), []byte(c.Portal.Username)) == 1
		passOK := subtle.ConstantTimeCompare([]byte(hex.EncodeToString(sum[:])), []byte(c.Portal.PasswordSHA256)) == 1
		if !userOK || !passOK {
			s.renderLogin(w, http.StatusUnauthorized, "用户名或密码不正确", user)
			return
		}
		http.SetCookie(w, s.newSessionCookie(c, user))
		http.Redirect(w, r, "/admin", http.StatusSeeOther)
		return
	}
	if s.sessionUser(c, r) != "" {
		http.Redirect(w, r, "/admin", http.StatusFound)
		return
	}
	s.renderLogin(w, http.StatusOK, "", "")
}

func (s *Server) renderLogin(w http.ResponseWriter, code int, errMsg, user string) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(code)
	_ = loginTmpl.Execute(w, map[string]any{"Err": errMsg, "User": user, "Brand": s.current().Branding.Name})
}

var loginTmpl = template.Must(template.New("login").Parse(`<!DOCTYPE html>
<html lang="zh-CN"><head><meta charset="utf-8"><meta name="viewport" content="width=device-width,initial-scale=1">
<title>{{.Brand}} · 管理后台登录</title>
<style>
body{margin:0;min-height:100vh;display:grid;place-items:center;background:#f4f6fb;color:#1c2330;
 font-family:-apple-system,BlinkMacSystemFont,"Segoe UI","PingFang SC","Microsoft YaHei",sans-serif}
.box{width:min(92vw,380px);background:#fff;border:1px solid #e6e9f0;border-radius:18px;padding:26px 24px;
 box-shadow:0 8px 30px rgba(24,39,75,.08)}
.logo{width:44px;height:44px;border-radius:13px;background:linear-gradient(135deg,#1a6dff,#0fb8a0);display:grid;place-items:center;
 color:#fff;font-weight:800;margin-bottom:14px}
h1{font-size:19px;margin:0 0 4px}p{color:#6b7484;font-size:13px;margin:0 0 18px}
label{display:block;font-size:12.5px;color:#485468;margin:10px 0 5px}
input[type=text],input[type=password]{width:100%;box-sizing:border-box;border:1px solid #e6e9f0;border-radius:10px;
 padding:10px 12px;font-size:14px;outline:none;background:#f8f9fc}
input:focus{border-color:#1a6dff;background:#fff}
button{width:100%;margin-top:18px;padding:11px;border:0;border-radius:10px;font-size:14.5px;font-weight:700;color:#fff;
 background:linear-gradient(135deg,#1a6dff,#2f8bff);cursor:pointer}
.err{background:#fdecea;color:#b3261e;border-radius:9px;padding:8px 10px;font-size:12.5px;margin-bottom:12px}
.back{display:block;text-align:center;margin-top:14px;font-size:12.5px;color:#6b7484;text-decoration:none}
</style></head><body>
<form class="box" method="post" action="/admin/login">
 <div class="logo">CQ</div>
 <h1>{{.Brand}} 管理后台</h1>
 <p>仅限管理员登录</p>
 {{if .Err}}<div class="err">{{.Err}}</div>{{end}}
 <label for="u">用户名</label>
 <input id="u" name="username" type="text" value="{{.User}}" autocomplete="username" autofocus>
 <label for="p">口令</label>
 <input id="p" name="password" type="password" autocomplete="current-password">
 <button type="submit">登录</button>
 <a class="back" href="/portal">← 返回门户</a>
</form>
</body></html>`))

// ---------- admin actions ----------

func (s *Server) handleAdminAction(w http.ResponseWriter, r *http.Request, c *config.Config) {
	_ = r.ParseForm()
	if !checkCSRF(c, r, r.PostFormValue("csrf")) {
		http.Error(w, "invalid csrf token", http.StatusForbidden)
		return
	}
	op := r.PostFormValue("op")
	name := strings.TrimSpace(r.PostFormValue("name"))
	flash := func(msg string) {
		http.Redirect(w, r, "/admin?msg="+url.QueryEscape(msg), http.StatusSeeOther)
	}
	fail := func(msg string) {
		http.Redirect(w, r, "/admin?err="+url.QueryEscape(msg), http.StatusSeeOther)
	}
	ensureSiteToken := false
	var message string
	var cfg *config.Config
	var err error

	switch op {
	case "user.add":
		expires := strings.TrimSpace(r.PostFormValue("expires"))
		quota, _ := strconv.ParseInt(strings.TrimSpace(r.PostFormValue("quota")), 10, 64)
		routes := splitList(r.PostFormValue("routes"))
		remark := strings.TrimSpace(r.PostFormValue("remark"))
		cfg, err = s.mutateConfig(func(c *config.Config) error {
			if !nameRe.MatchString(name) {
				return fmt.Errorf("名称需为字母/数字/._-，最长 32 位")
			}
			if c.UserByName(name) != nil {
				return fmt.Errorf("名称 %q 已存在", name)
			}
			if expires != "" {
				if _, perr := config.ParseExpires(expires); perr != nil {
					return fmt.Errorf("到期时间格式应为 YYYY-MM-DD 或 RFC3339")
				}
			}
			if quota < 0 {
				return fmt.Errorf("配额不能为负")
			}
			for _, rt := range routes {
				if !validCIDR(rt) {
					return fmt.Errorf("网段格式错误: %s", rt)
				}
			}
			c.Users = append(c.Users, config.User{
				Name: name, UUID: config.GenerateUUID(), Token: config.GenerateToken(),
				Routes: routes, Expires: expires, QuotaBytes: quota, Remark: remark,
			})
			return nil
		})
		message = "已添加个人客户端 " + name
	case "user.disable", "user.enable":
		cfg, err = s.mutateConfig(func(c *config.Config) error {
			u := c.UserByName(name)
			if u == nil {
				return fmt.Errorf("个人客户端 %q 不存在", name)
			}
			u.Disabled = op == "user.disable"
			return nil
		})
		if op == "user.disable" {
			message = "已禁用个人客户端 " + name
		} else {
			message = "已启用个人客户端 " + name
		}
	case "user.rotate":
		cfg, err = s.mutateConfig(func(c *config.Config) error {
			u := c.UserByName(name)
			if u == nil {
				return fmt.Errorf("个人客户端 %q 不存在", name)
			}
			u.UUID = config.GenerateUUID()
			u.Token = config.GenerateToken()
			return nil
		})
		message = "已轮换个人客户端 " + name + " 的 UUID 与订阅 token"
	case "user.rm":
		cfg, err = s.mutateConfig(func(c *config.Config) error {
			for i, u := range c.Users {
				if u.Name == name {
					c.Users = append(c.Users[:i], c.Users[i+1:]...)
					return nil
				}
			}
			return fmt.Errorf("个人客户端 %q 不存在", name)
		})
		message = "已删除个人客户端 " + name
	case "site.add":
		kind := r.PostFormValue("kind")
		if kind == "" {
			kind = "site"
		}
		lan := splitList(r.PostFormValue("lan_cidrs"))
		routes := splitList(r.PostFormValue("routes"))
		allowLAN := r.PostFormValue("allow_lan") == "on" || r.PostFormValue("allow_lan") == "1" || r.PostFormValue("allow_lan") == "true"
		tip := strings.TrimSpace(r.PostFormValue("tunnel_ip"))
		remark := strings.TrimSpace(r.PostFormValue("remark"))
		keyPath := filepath.Join(filepath.Dir(s.cfgPath), "keys", name+".key")
		cfg, err = s.mutateConfig(func(c *config.Config) error {
			if !nameRe.MatchString(name) {
				return fmt.Errorf("站点名称需为字母/数字/._-，最长 32 位")
			}
			if c.SiteByName(name) != nil {
				return fmt.Errorf("网关客户端 %q 已存在", name)
			}
			if kind != "site" && kind != "windows" {
				return fmt.Errorf("类型只能是 site 或 windows")
			}
			for _, rt := range append(append([]string{}, lan...), routes...) {
				if !validCIDR(rt) {
					return fmt.Errorf("网段格式错误: %s", rt)
				}
			}
			if tip == "" {
				var nerr error
				tip, nerr = c.NextTunnelIP()
				if nerr != nil {
					return nerr
				}
			} else {
				var verr error
				tip, verr = config.ValidateTunnelIP(c, tip)
				if verr != nil {
					return verr
				}
			}
			if err := config.WriteFileAtomic(keyPath, []byte(config.GenerateKeyHex()+"\n"), 0o600); err != nil {
				return fmt.Errorf("写入站点密钥失败: %w", err)
			}
			c.Sites = append(c.Sites, config.Site{
				Name: name, Kind: kind, TunnelIP: tip, KeyFile: keyPath,
				AllowLAN: allowLAN, LANCIDRs: config.DedupCIDRs(lan), Routes: config.DedupCIDRs(routes), Remark: remark,
			})
			return nil
		})
		message = "已添加网关客户端 " + name + "，邀请已生成"
		ensureSiteToken = true
	case "site.rm":
		keyFile := ""
		if site := c.SiteByName(name); site != nil {
			keyFile = site.KeyFile
		}
		cfg, err = s.mutateConfig(func(c *config.Config) error {
			for i, st := range c.Sites {
				if st.Name == name {
					c.Sites = append(c.Sites[:i], c.Sites[i+1:]...)
					return nil
				}
			}
			return fmt.Errorf("网关客户端 %q 不存在", name)
		})
		if err == nil {
			if keyFile != "" && strings.HasPrefix(keyFile, filepath.Join(filepath.Dir(s.cfgPath), "keys")) {
				_ = os.Remove(keyFile)
			}
			_ = s.st.DropSiteToken(name)
			_ = s.st.DropSiteDevice(name)
		}
		message = "已删除网关客户端 " + name
	case "site.setlan":
		lan := splitList(r.PostFormValue("lan_cidrs"))
		cfg, err = s.mutateConfig(func(c *config.Config) error {
			site := c.SiteByName(name)
			if site == nil {
				return fmt.Errorf("网关客户端 %q 不存在", name)
			}
			for _, rt := range lan {
				if !validCIDR(rt) {
					return fmt.Errorf("网段格式错误: %s", rt)
				}
			}
			site.LANCIDRs = config.DedupCIDRs(lan)
			return nil
		})
		message = "已更新网关客户端 " + name + " 的局域网网段"
	case "site.rotatetoken":
		if c.SiteByName(name) == nil {
			err = fmt.Errorf("网关客户端 %q 不存在", name)
			break
		}
		_, err = s.st.RotateSiteToken(name)
		message = "已轮换网关客户端 " + name + " 的路由同步 token"
	case "site.unbind":
		if c.SiteByName(name) == nil {
			err = fmt.Errorf("网关客户端 %q 不存在", name)
			break
		}
		_, err = s.st.ResetSiteDevice(name, activationTTL)
		message = "已解绑网关客户端 " + name + " 的设备，并生成新的激活码；请重新发送邀请给新设备"
	case "user.claim":
		if c.UserByName(name) == nil {
			err = fmt.Errorf("个人客户端 %q 不存在", name)
			break
		}
		var tok string
		tok, err = s.st.NewUserClaim(name, claimTTL)
		if err == nil {
			message = "已生成一次性领取链接（24 小时内有效）：" + portalBase(c) + "/claim/" + tok
		}
	default:
		err = fmt.Errorf("未知操作 %q", op)
	}
	if err != nil {
		log.Printf("admin: op=%s name=%s result=error err=%q", op, name, err.Error())
		fail(err.Error())
		return
	}
	if ensureSiteToken {
		if _, serr := s.st.EnsureSiteToken(name); serr != nil {
			fail("状态保存失败: " + serr.Error())
			return
		}
	}
	if cfg != nil {
		_, _ = s.st.BumpRev()
		rep := apply.AutoSync(cfg)
		if len(rep.Messages) > 0 {
			message += "；" + strings.Join(rep.Messages, "；")
		}
	}
	log.Printf("admin: op=%s name=%s result=ok msg=%q", op, name, message)
	flash(message)
}

// mutateConfig loads the latest config, applies fn, validates and persists it.
func (s *Server) mutateConfig(fn func(c *config.Config) error) (*config.Config, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	c := s.cfg
	if s.cfgPath != "" {
		if fresh, err := config.Load(s.cfgPath); err == nil {
			c = fresh
		}
	}
	if err := fn(c); err != nil {
		return nil, err
	}
	if s.cfgPath == "" {
		c.ApplyDefaults()
		if err := c.Validate(); err != nil {
			return nil, err
		}
	} else if err := config.Save(s.cfgPath, c); err != nil {
		return nil, err
	}
	s.cfg = c
	if fi, err := os.Stat(s.cfgPath); err == nil {
		s.cfgMtime = fi.ModTime()
	} else {
		s.cfgMtime = time.Now()
	}
	return c, nil
}

func splitList(s string) []string {
	var out []string
	for _, p := range strings.FieldsFunc(s, func(r rune) bool { return r == ',' || r == ' ' || r == '\n' || r == '\t' }) {
		if p = strings.TrimSpace(p); p != "" {
			out = append(out, p)
		}
	}
	return out
}

func validCIDR(s string) bool {
	ip, _, err := net.ParseCIDR(strings.TrimSpace(s))
	return err == nil && ip.To4() != nil
}

// ---------- admin QR / invite downloads ----------

func (s *Server) handleAdminQR(w http.ResponseWriter, r *http.Request, c *config.Config, name string) {
	name = strings.TrimSuffix(name, ".png")
	name, _ = url.PathUnescape(name)
	kind := r.URL.Query().Get("kind")
	base := strings.TrimRight(c.PortalURL, "/")
	if base == "" {
		base = "http://" + c.Portal.Listen
	}
	var content string
	switch kind {
	case "invite":
		if site := c.SiteByName(name); site != nil {
			if inv, bound, ierr := s.siteInvite(c, *site); ierr == nil && !bound {
				content, _ = inv.Link()
			}
		}
	case "install":
		if u := c.UserByName(name); u != nil {
			content = sub.InstallURL(base, c, *u)
		}
	}
	if content == "" {
		http.NotFound(w, r)
		return
	}
	png, err := qrcode.Encode(content, qrcode.Medium, 512)
	if err != nil {
		http.Error(w, "qr error", http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "image/png")
	w.Header().Set("Cache-Control", "no-store")
	_, _ = w.Write(png)
}

func (s *Server) handleAdminInviteDownload(w http.ResponseWriter, r *http.Request, c *config.Config, raw string) {
	name := strings.TrimSuffix(raw, ".cqlan")
	name, _ = url.PathUnescape(name)
	site := c.SiteByName(name)
	if site == nil || site.Disabled {
		http.NotFound(w, r)
		return
	}
	inv, bound, err := s.siteInvite(c, *site)
	if err != nil {
		http.Error(w, "invite error", http.StatusInternalServerError)
		return
	}
	if bound {
		http.Error(w, "site already bound to a device; unbind first", http.StatusConflict)
		return
	}
	b, err := inv.MarshalJSONIndent()
	if err != nil {
		http.Error(w, "invite error", http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Content-Disposition", fmt.Sprintf("attachment; filename=%q", name+".cqlan"))
	_, _ = w.Write(append(b, '\n'))
}

// ---------- admin view model ----------

type adminUser struct {
	Name         string
	Remark       string
	Active       bool
	Status       string
	Expires      string
	Quota        string
	Used         string
	Routes       []string
	Hits         int64
	LastSeen     string
	LastIP       string
	SubURL       string
	InstallURL   string
	QRURL        string
	HasClaim     bool
	ClaimURL     string
	ClaimExpires string
	ClaimUsed    bool
	ClaimUsedAt  string
	ClaimUsedIP  string
}

type adminSite struct {
	Name        string
	Kind        string
	KindLabel   string
	TunnelIP    string
	AllowLAN    bool
	LANCIDRs    []string
	Routes      []string
	InviteLink  string
	QRURL       string
	DownloadURL string
	InviteOK    bool
	RoutesURL   string
	SyncCmd     string
	Token       string
	KeyMissing  bool
	Bound       bool
	BoundAt     string
}

type adminData struct {
	Brand         string
	PortalURL     string
	PublicHost    string
	Version       string
	Rev           int64
	CSRF          string
	Msg           string
	Err           string
	Users         []adminUser
	Sites         []adminSite
	AllowInternet bool
	AutoSingbox   bool
	AutoRawgre    bool
	AllowedCIDRs  []string
	QuickLinks    int
}

func (s *Server) buildAdminData(c *config.Config, r *http.Request) adminData {
	base := strings.TrimRight(c.PortalURL, "/")
	if base == "" {
		base = "http://" + c.Portal.Listen
	}
	d := adminData{
		Brand:         c.Branding.Name,
		PortalURL:     base,
		PublicHost:    c.PublicHost,
		Version:       Version,
		Rev:           s.st.Rev(),
		CSRF:          csrfFor(c, r),
		Msg:           r.URL.Query().Get("msg"),
		Err:           r.URL.Query().Get("err"),
		AllowInternet: c.VLESS.AllowInternet,
		AutoSingbox:   c.VLESS.AutoApplyEnabled(),
		AutoRawgre:    c.Rawgre.AutoApplyEnabled(),
		AllowedCIDRs:  c.ClientAllowedCIDRs(),
		QuickLinks:    len(c.Portal.QuickLinks),
	}
	for _, u := range c.Users {
		au := adminUser{
			Name: u.Name, Remark: u.Remark, Active: true, Status: "正常",
			Expires:    sub.ExpiresText(u),
			Routes:     c.EffectiveUserRoutes(u),
			SubURL:     sub.SubscriptionURL(base, u.Token),
			InstallURL: sub.InstallURL(base, c, u),
			QRURL:      "/admin/qr/" + url.PathEscape(u.Name) + ".png?kind=install",
		}
		if ok, why := config.UserActive(u, time.Now()); !ok {
			au.Active = false
			au.Status = map[string]string{"disabled": "已停用", "expired": "已过期"}[why]
			if au.Status == "" {
				au.Status = "不可用"
			}
		}
		st := s.st.Stat(u.Name)
		au.Hits = st.Hits
		au.LastSeen = st.LastSeen
		au.LastIP = st.LastIP
		au.Used = sub.FormatBytes(st.UploadBytes)
		if u.QuotaBytes > 0 {
			au.Quota = sub.FormatBytes(u.QuotaBytes)
		} else {
			au.Quota = "不限"
		}
		if cl := s.st.UserClaimInfo(u.Name); cl.Token != "" {
			au.HasClaim = true
			au.ClaimExpires = cl.Expires
			if cl.UsedAt != "" {
				au.ClaimUsed = true
				au.ClaimUsedAt = cl.UsedAt
				au.ClaimUsedIP = cl.UsedIP
			} else if t, perr := time.Parse(time.RFC3339, cl.Expires); perr == nil && time.Now().Before(t) {
				au.ClaimURL = base + "/claim/" + cl.Token
			}
		}
		d.Users = append(d.Users, au)
	}
	sort.SliceStable(d.Users, func(i, j int) bool { return d.Users[i].Name < d.Users[j].Name })
	for _, site := range c.Sites {
		as := adminSite{
			Name: site.Name, TunnelIP: site.TunnelIP, AllowLAN: site.AllowLAN,
			LANCIDRs: site.LANCIDRs, Routes: c.EffectiveSiteRoutes(site),
			Token: s.st.SiteToken(site.Name),
		}
		as.Kind = site.Kind
		if site.Kind == "windows" {
			as.KindLabel = "网关客户端 · Windows"
		} else {
			as.KindLabel = "网关客户端"
		}
		if dev := s.st.Device(site.Name); dev.PubKey != "" {
			as.Bound = true
			as.BoundAt = dev.BoundAt
		}
		if _, err := os.Stat(site.KeyFile); err != nil {
			as.KeyMissing = true
		} else if !as.Bound {
			if inv, bound, ierr := s.siteInvite(c, site); ierr == nil && !bound {
				if link, lerr := inv.Link(); lerr == nil {
					as.InviteOK = true
					as.InviteLink = link
					as.QRURL = "/admin/qr/" + url.PathEscape(site.Name) + ".png?kind=invite"
					as.DownloadURL = "/admin/site/" + url.PathEscape(site.Name) + ".cqlan"
				}
			}
		}
		if as.Token != "" {
			as.RoutesURL = base + "/api/routes/" + as.Token
			as.SyncCmd = fmt.Sprintf("cqlan-route-sync.sh --server %s --token %s --iface rawgre0 --src %s", base, as.Token, site.TunnelIP)
		}
		d.Sites = append(d.Sites, as)
	}
	sort.SliceStable(d.Sites, func(i, j int) bool { return d.Sites[i].Name < d.Sites[j].Name })
	return d
}
