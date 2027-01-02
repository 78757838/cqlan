package web

import (
	"bytes"
	"fmt"
	"log"
	"net/http"
	"net/url"
	"os"
	"sort"
	"strings"
	"time"

	"github.com/cqiot/cqlan/internal/config"
)

// Version is stamped by the CLI (-ldflags -X main.Version=...).
var Version = "dev"

// portalDownload is a file offered in the downloads directory.
type portalDownload struct {
	Name string
	Size string
	URL  string
	Note string
}

type portalQuickLink struct {
	Name string
	URL  string
}

// portalData is the public landing page: downloads + how-to (no secrets).
type portalData struct {
	Brand         string
	BrandURL      string
	BrandFAQ      string
	PortalURL     string
	Version       string
	GeneratedAt   string
	AdminURL      string
	PublicAccess  bool
	LocalFiles    []portalDownload
	KaringLinks   []portalDownload
	QuickLinks    []portalQuickLink
	ShowInternal  bool
	ShowGatewayDL bool
	ReleaseNote   string
}

// releaseNoteFile is the optional changelog placed in the downloads directory.
// The portal renders its latest lines so the public page always shows the
// current release/progress without rebuilding the binary.
const releaseNoteFile = "CHANGELOG.md"
const releaseNoteMaxLines = 40

func (s *Server) buildPortalData(cfg *config.Config, showInternal bool) portalData {
	base := strings.TrimRight(cfg.PortalURL, "/")
	if base == "" {
		base = "http://" + cfg.Portal.Listen
	}
	d := portalData{
		Brand:        cfg.Branding.Name,
		BrandURL:     cfg.Branding.URL,
		BrandFAQ:     cfg.Branding.FAQ,
		PortalURL:    base,
		Version:      Version,
		GeneratedAt:  time.Now().Format("2006-01-02 15:04"),
		AdminURL:     "/admin",
		PublicAccess: cfg.Portal.PasswordSHA256 != "",
		ShowInternal: showInternal,
	}
	// Public Karing links (personal client).
	d.KaringLinks = []portalDownload{
		{Name: "Karing · Android APK（官方发布页）", URL: "https://github.com/KaringX/karing/releases/latest", Note: "手机 / 平板"},
		{Name: "Karing · iOS（App Store，需非大陆区 Apple ID）", URL: "https://apps.apple.com/app/karing/id6472431552", Note: "iPhone / iPad"},
		{Name: "Karing · Windows / macOS / Linux（官方发布页）", URL: "https://github.com/KaringX/karing/releases/latest", Note: "电脑"},
	}
	// Latest progress, published as a plain changelog in the downloads dir.
	if cfg.Portal.DownloadsDir != "" {
		if b, err := os.ReadFile(cfg.Portal.DownloadsDir + "/" + releaseNoteFile); err == nil {
			lines := strings.Split(strings.ReplaceAll(string(b), "\r\n", "\n"), "\n")
			if len(lines) > releaseNoteMaxLines {
				lines = lines[:releaseNoteMaxLines]
			}
			d.ReleaseNote = strings.TrimRight(strings.Join(lines, "\n"), "\n")
		}
	}
	// Local files mounted at /downloads/.
	if cfg.Portal.DownloadsDir != "" {
		if entries, err := os.ReadDir(cfg.Portal.DownloadsDir); err == nil {
			for _, e := range entries {
				if e.IsDir() || strings.HasPrefix(e.Name(), ".") || e.Name() == releaseNoteFile {
					continue
				}
				fi, err := e.Info()
				if err != nil {
					continue
				}
				d.LocalFiles = append(d.LocalFiles, portalDownload{
					Name: e.Name(),
					Size: humanSize(fi.Size()),
					URL:  "/downloads/" + url.PathEscape(e.Name()),
					Note: downloadNote(e.Name()),
				})
			}
			sort.SliceStable(d.LocalFiles, func(i, j int) bool { return d.LocalFiles[i].Name < d.LocalFiles[j].Name })
		}
	}
	for _, l := range d.LocalFiles {
		if strings.Contains(strings.ToLower(l.Name), "windows") || strings.HasSuffix(strings.ToLower(l.Name), ".exe") {
			d.ShowGatewayDL = true
		}
	}
	if showInternal {
		for _, l := range cfg.Portal.QuickLinks {
			d.QuickLinks = append(d.QuickLinks, portalQuickLink{Name: l.Name, URL: l.URL})
		}
	}
	return d
}

func downloadNote(name string) string {
	n := strings.ToLower(name)
	switch {
	case strings.HasPrefix(n, "cq-lan-fnos") && strings.HasSuffix(n, ".fpk"):
		return "飞牛 fnOS 网关客户端（应用中心手动安装）"
	case strings.HasPrefix(n, "cqlan-gateway") && strings.HasSuffix(n, ".spk"):
		return "群晖 DSM 网关客户端套件"
	case strings.Contains(n, "windows") && (strings.HasSuffix(n, ".exe") || strings.HasSuffix(n, ".zip")):
		if mock := strings.HasSuffix(n, ".zip"); mock {
			return "旧版 Windows 客户端（已停止维护，建议用 Karing 个人客户端）"
		}
		return "Windows 网关客户端（单文件，以管理员身份运行）"
	case strings.HasSuffix(n, ".sh") && strings.Contains(n, "openwrt"):
		return "OpenWrt 网关客户端安装脚本（SSH 执行）"
	case strings.HasSuffix(n, ".sh") && strings.Contains(n, "gateway"):
		return "Linux 网关客户端安装脚本（SSH 执行）"
	case strings.HasSuffix(n, ".sh") && strings.Contains(n, "server"):
		return "服务端一键安装脚本（全新机器部署用）"
	case strings.HasSuffix(n, "cqlan.rsa.pub"):
		return "apk 签名公钥（装 LuCI .apk 前放入 /etc/apk/keys/）"
	case strings.EqualFold(n, "sha256sums"):
		return "安装包 SHA256 校验和"
	case strings.EqualFold(n, releaseNoteFile):
		return "版本更新记录"
	case strings.HasPrefix(n, "luci-app-cqlan") && strings.HasSuffix(n, ".apk"):
		return "OpenWrt LuCI 管理页安装包（apk 包管理器，需先装 cqlan.rsa.pub）"
	case strings.HasPrefix(n, "luci-app-cqlan") && strings.HasSuffix(n, ".ipk"):
		return "OpenWrt LuCI 管理页安装包（opkg 上传安装）"
	case strings.HasSuffix(n, ".apk"):
		return "Karing 安卓安装包（个人客户端）"
	case strings.HasSuffix(n, ".fpk"):
		return "飞牛 fnOS 网关客户端（应用中心手动安装）"
	case strings.HasSuffix(n, ".spk"):
		return "群晖 DSM 网关客户端套件"
	case strings.HasSuffix(n, ".ipk"):
		return "OpenWrt 安装包"
	case strings.HasSuffix(n, ".deb"):
		return "Debian / Ubuntu 安装包"
	case strings.HasSuffix(n, ".dmg"):
		return "macOS 安装包"
	case strings.HasSuffix(n, ".exe"), strings.HasSuffix(n, ".msi"):
		return "Windows 客户端"
	case strings.HasSuffix(n, ".zip"):
		return "压缩包"
	default:
		return "安装包"
	}
}

func humanSize(n int64) string {
	const unit = 1024
	if n < unit {
		return fmt.Sprintf("%d B", n)
	}
	div, exp := int64(unit), 0
	for v := n / unit; v >= unit; v /= unit {
		div *= unit
		exp++
	}
	return fmt.Sprintf("%.1f %ciB", float64(n)/float64(div), "KMGTPE"[exp])
}

func (s *Server) handlePortal(w http.ResponseWriter, r *http.Request) {
	if r.URL.Path != "/portal" {
		http.NotFound(w, r)
		return
	}
	cfg := s.current()
	data := s.buildPortalData(cfg, isPrivateClient(r.RemoteAddr))
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	var buf bytes.Buffer
	if err := portalTmpl.Execute(&buf, data); err != nil {
		log.Printf("portal template: %v", err)
		http.Error(w, "template error", http.StatusInternalServerError)
		return
	}
	_, _ = w.Write(buf.Bytes())
}

// handlePortalSub handles /portal/... paths; the old QR/invite endpoints were
// moved to the authenticated admin console, so everything else is 404.
func (s *Server) handlePortalSub(w http.ResponseWriter, r *http.Request) {
	http.NotFound(w, r)
}
