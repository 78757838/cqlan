package web

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/cqiot/cqlan/internal/config"
)

func TestDownloadNoteLuCIPackages(t *testing.T) {
	cases := []struct {
		name string
		want string
	}{
		{"luci-app-cqlan-0.10.1-r1.apk", "OpenWrt LuCI 管理页安装包"},
		{"luci-app-cqlan_0.10.1-r1_all.ipk", "OpenWrt LuCI 管理页安装包"},
		{"cqlan.rsa.pub", "apk 签名公钥"},
		{"SHA256SUMS", "校验和"},
		{"CHANGELOG.md", "版本更新记录"},
		{"karing_1.2.28.3100_android_arm64-v8a.apk", "Karing 安卓安装包"},
		{"cqlan-install-gateway-openwrt.sh", "OpenWrt 网关客户端安装脚本"},
	}
	for _, c := range cases {
		got := downloadNote(c.name)
		if !strings.Contains(got, c.want) {
			t.Errorf("downloadNote(%q) = %q, want containing %q", c.name, got, c.want)
		}
	}
}

func TestBuildPortalDataReleaseNote(t *testing.T) {
	dir := t.TempDir()
	note := "## v0.10.1 (2027-01-02)\n- 门户页显示最近更新\n- LuCI 包由 CI 自动构建\n"
	if err := os.WriteFile(filepath.Join(dir, releaseNoteFile), []byte(note), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "luci-app-cqlan-0.10.1-r1.apk"), []byte("fixture"), 0o644); err != nil {
		t.Fatal(err)
	}
	cfg := &config.Config{Portal: config.PortalConfig{DownloadsDir: dir}}
	d := (&Server{}).buildPortalData(cfg, false)

	if !strings.Contains(d.ReleaseNote, "v0.10.1") || !strings.Contains(d.ReleaseNote, "CI 自动构建") {
		t.Fatalf("release note not loaded: %q", d.ReleaseNote)
	}
	if len(d.LocalFiles) != 1 || d.LocalFiles[0].Name != "luci-app-cqlan-0.10.1-r1.apk" {
		t.Fatalf("local files = %+v, want only the apk (changelog excluded)", d.LocalFiles)
	}
	if !strings.Contains(d.LocalFiles[0].Note, "LuCI 管理页安装包") {
		t.Errorf("apk note = %q", d.LocalFiles[0].Note)
	}

	// Long changelogs are truncated to the configured number of lines.
	long := strings.Repeat("progress line\n", releaseNoteMaxLines+20)
	if err := os.WriteFile(filepath.Join(dir, releaseNoteFile), []byte(long), 0o644); err != nil {
		t.Fatal(err)
	}
	d = (&Server{}).buildPortalData(cfg, false)
	if got := len(strings.Split(d.ReleaseNote, "\n")); got != releaseNoteMaxLines {
		t.Errorf("release note lines = %d, want %d", got, releaseNoteMaxLines)
	}

	// The changelog is rendered as escaped text, never as markup.
	inj := "<script>alert(1)</script>"
	if err := os.WriteFile(filepath.Join(dir, releaseNoteFile), []byte(inj), 0o644); err != nil {
		t.Fatal(err)
	}
	d = (&Server{}).buildPortalData(cfg, false)
	var buf bytes.Buffer
	if err := portalTmpl.Execute(&buf, d); err != nil {
		t.Fatal(err)
	}
	html := buf.String()
	if !strings.Contains(html, "最近更新") || strings.Contains(html, inj) {
		t.Errorf("release note not escaped in portal html")
	}
}
