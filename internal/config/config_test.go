package config

import (
	"errors"
	"net/netip"
	"os"
	"path/filepath"
	"testing"

	"zblog/internal/domain"
)

func mapLookup(m map[string]string) func(string) (string, bool) {
	return func(k string) (string, bool) {
		v, ok := m[k]
		return v, ok
	}
}

func TestLoadDefaults(t *testing.T) {
	cfg, err := LoadFromLookup(mapLookup(nil))
	if err != nil {
		t.Fatalf("默认配置加载失败: %v", err)
	}
	if cfg.SiteURL != "http://localhost:8080" {
		t.Errorf("默认 SiteURL 异常: %q", cfg.SiteURL)
	}
	if cfg.Addr != ":8080" || cfg.DockerBindHost != "127.0.0.1" || cfg.HostPort != 8080 || cfg.RealIPHeader != "" || cfg.AdminPath != "/admin" || cfg.DataDir != "/data" {
		t.Errorf("默认基础字段异常: %+v", cfg)
	}
	if cfg.MaxUploadMB != 500 || cfg.WebPQuality != 82 || cfg.LogLevel != "info" || cfg.TZ != "Asia/Shanghai" {
		t.Errorf("默认业务参数异常: %+v", cfg)
	}
	if cfg.IsHTTPS() {
		t.Errorf("默认 http 不应判定为 HTTPS")
	}
	if !cfg.IsTrustedProxy(netip.MustParseAddr("127.0.0.1")) {
		t.Errorf("默认应信任 127.0.0.1")
	}
	if cfg.IsTrustedProxy(netip.MustParseAddr("8.8.8.8")) {
		t.Errorf("默认不应信任公网 IP 8.8.8.8")
	}
}

func TestLoadCustomAndValidation(t *testing.T) {
	cfg, err := LoadFromLookup(mapLookup(map[string]string{
		"ZBLOG_SITE_URL":        "https://Blog.Example.com/",
		"ZBLOG_ADDR":            "0.0.0.0:9090",
		"ZBLOG_BIND_HOST":       "0.0.0.0",
		"ZBLOG_HOST_PORT":       "28080",
		"ZBLOG_REAL_IP_HEADER":  "X-Real-IP",
		"ZBLOG_DATA_DIR":        "/tmp/zblog-test",
		"ZBLOG_ADMIN_PATH":      "/studio-x9k/",
		"ZBLOG_TRUSTED_PROXIES": "127.0.0.1, 172.16.0.0/12",
		"ZBLOG_INDEXNOW_KEY":    "abcd1234abcd1234abcd1234abcd1234",
		"ZBLOG_AI_BASE_URL":     "https://api.openai.com/v1/",
		"ZBLOG_AI_API_KEY":      "sk-test-1234567890",
		"ZBLOG_AI_MODEL":        "gpt-4o-mini",
		"ZBLOG_MAX_UPLOAD_MB":   "15",
		"ZBLOG_WEBP_QUALITY":    "85",
		"ZBLOG_LOG_LEVEL":       "DEBUG",
	}))
	if err != nil {
		t.Fatalf("合法自定义配置加载失败: %v", err)
	}
	if !cfg.IsHTTPS() || cfg.SiteURL != "https://blog.example.com" {
		t.Errorf("SiteURL 规范化异常: %q", cfg.SiteURL)
	}
	if cfg.DockerBindHost != "0.0.0.0" || cfg.HostPort != 28080 || cfg.RealIPHeader != "X-Real-IP" {
		t.Errorf("Docker 监听/真实 IP 请求头配置加载异常: %+v", cfg)
	}
	if cfg.AdminPath != "/studio-x9k" {
		t.Errorf("AdminPath 规范化异常: %q", cfg.AdminPath)
	}
	if cfg.AIBaseURL != "https://api.openai.com/v1" {
		t.Errorf("AIBaseURL 应去除尾斜杠: %q", cfg.AIBaseURL)
	}
	if !cfg.IsTrustedProxy(netip.MustParseAddr("172.18.0.1")) {
		t.Errorf("应匹配 Docker 网桥 CIDR 172.16.0.0/12")
	}
	hcURL, err := cfg.HealthcheckURL()
	if err != nil || hcURL != "http://127.0.0.1:9090/healthz" {
		t.Errorf("HealthcheckURL 解析 0.0.0.0:9090 异常: got=%q, err=%v", hcURL, err)
	}
	explicitCfg := &Config{Addr: "10.0.0.8:9090"}
	if got, gErr := explicitCfg.HealthcheckURL(); gErr != nil || got != "http://10.0.0.8:9090/healthz" {
		t.Errorf("HealthcheckURL 应保留显式非通配绑定地址: got=%q, err=%v", got, gErr)
	}
	v6Cfg := &Config{Addr: "[::]:9090"}
	if got, gErr := v6Cfg.HealthcheckURL(); gErr != nil || got != "http://[::1]:9090/healthz" {
		t.Errorf("HealthcheckURL 应将 :: 规范化为 [::1]: got=%q, err=%v", got, gErr)
	}

	// 验证非法参数拦截。
	badCases := []map[string]string{
		{"ZBLOG_BIND_HOST": "example.com"},
		{"ZBLOG_BIND_HOST": "127.0.0.1:8080"},
		{"ZBLOG_HOST_PORT": "0"},
		{"ZBLOG_HOST_PORT": "65536"},
		{"ZBLOG_REAL_IP_HEADER": "Authorization"},
		{"ZBLOG_REAL_IP_HEADER": "Invalid Header"},
		{"ZBLOG_ADMIN_PATH": "/api"},
		{"ZBLOG_TRUSTED_PROXIES": "not-an-ip"},
		{"ZBLOG_INDEXNOW_KEY": "too-short"},
		{"ZBLOG_AI_BASE_URL": "file:///etc/passwd"},
		{"ZBLOG_MAX_UPLOAD_MB": "0"},
		{"ZBLOG_MAX_UPLOAD_MB": "2049"},
		{"ZBLOG_WEBP_QUALITY": "101"},
		{"ZBLOG_LOG_LEVEL": "verbose"},
	}
	for _, env := range badCases {
		if _, err := LoadFromLookup(mapLookup(env)); !errors.Is(err, domain.ErrValidation) {
			t.Errorf("期望非法配置 %v 返回 ErrValidation，实际: %v", env, err)
		}
	}
}

func TestEnsureDataDirsAndCleanTmp(t *testing.T) {
	tmp := t.TempDir()
	cfg, err := LoadFromLookup(mapLookup(map[string]string{
		"ZBLOG_DATA_DIR": tmp,
	}))
	if err != nil {
		t.Fatalf("加载配置失败: %v", err)
	}
	if err := cfg.EnsureDataDirs(); err != nil {
		t.Fatalf("EnsureDataDirs 失败: %v", err)
	}

	expectedDirs := []string{
		cfg.DBDir(),
		cfg.ConfigDir(),
		cfg.UploadsDir(),
		cfg.UploadTmpDir(),
		cfg.ReleasesDir(),
		cfg.WWWTmpDir(),
	}
	for _, dir := range expectedDirs {
		info, err := os.Stat(dir)
		if err != nil || !info.IsDir() {
			t.Errorf("期望目录已创建: %s (err=%v)", dir, err)
		}
	}

	// 写入残余临时文件后测试清理。
	stale1 := filepath.Join(cfg.UploadTmpDir(), "stale.in")
	stale2 := filepath.Join(cfg.WWWTmpDir(), "current.new")
	if err := os.WriteFile(stale1, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(stale2, []byte("y"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := cfg.CleanTmpDirs(); err != nil {
		t.Fatalf("CleanTmpDirs 失败: %v", err)
	}
	for _, p := range []string{stale1, stale2} {
		if _, err := os.Stat(p); !os.IsNotExist(err) {
			t.Errorf("期望残余临时文件 %s 已被清除", p)
		}
	}
}
