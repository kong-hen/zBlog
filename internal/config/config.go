package config

import (
	"fmt"
	"net"
	"net/netip"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"zblog/internal/domain"
)

// Config 汇总设计规范 8.4 节全部运行时环境变量与派生路径配置。
type Config struct {
	SiteURL              string
	Addr                 string
	DockerBindHost       string
	HostPort             int
	RealIPHeader         string
	DataDir              string
	AdminPath      string
	AdminUser             string
	AdminPassword         string
	TrustedProxies        []netip.Prefix
	TrustedProxiesFromEnv bool
	IndexNowKey           string
	AIBaseURL            string
	AIAPIKey             string
	AIModel              string
	MaxUploadMB          int
	WebPQuality          int
	LogLevel             string
	TZ                   string
	AllowPrivateOutbound bool
	EnableHSTS           bool
}

// Load 从进程环境变量加载并校验运行配置。
func Load() (*Config, error) {
	return LoadFromLookup(os.LookupEnv)
}

// LoadFromLookup 使用自定义查找函数加载配置（便于单元测试并行隔离）。
func LoadFromLookup(lookup func(string) (string, bool)) (*Config, error) {
	get := func(key, fallback string) string {
		if v, ok := lookup(key); ok {
			return strings.TrimSpace(v)
		}
		return fallback
	}

	rawSiteURL := get("ZBLOG_SITE_URL", "http://localhost:8080")
	if rawSiteURL == "" {
		rawSiteURL = "http://localhost:8080"
	}
	siteURL, err := domain.NormalizeSiteURL(rawSiteURL)
	if err != nil {
		return nil, err
	}

	addr := get("ZBLOG_ADDR", ":8080")
	if addr == "" {
		addr = ":8080"
	}
	if _, _, err := net.SplitHostPort(addr); err != nil {
		return nil, domain.NewValidationError("ZBLOG_ADDR", fmt.Sprintf("监听地址格式非法: %v", err))
	}

	rawBindHost := get("ZBLOG_BIND_HOST", domain.DefaultDockerListenHost)
	if rawBindHost == "" {
		rawBindHost = domain.DefaultDockerListenHost
	}
	if err := domain.ValidateDockerListenHost(rawBindHost); err != nil {
		return nil, domain.NewValidationError("ZBLOG_BIND_HOST", err.Error())
	}
	dockerBindHost := domain.NormalizeDockerListenHost(rawBindHost)

	hostPort, err := parseBoundedInt("ZBLOG_HOST_PORT", get("ZBLOG_HOST_PORT", "8080"), 8080, 1, 65535)
	if err != nil {
		return nil, err
	}

	realIPHeader := get("ZBLOG_REAL_IP_HEADER", "")
	if realIPHeader != "" {
		if err := domain.ValidateRealIPHeader(realIPHeader); err != nil {
			return nil, domain.NewValidationError("ZBLOG_REAL_IP_HEADER", err.Error())
		}
	}

	dataDir := get("ZBLOG_DATA_DIR", "/data")
	if dataDir == "" {
		dataDir = "/data"
	}
	dataDir = filepath.Clean(dataDir)

	adminPath, err := domain.NormalizeAdminPath(get("ZBLOG_ADMIN_PATH", "/admin"))
	if err != nil {
		return nil, err
	}

	rawProxies := get("ZBLOG_TRUSTED_PROXIES", "")
	trustedProxiesFromEnv := rawProxies != ""
	if rawProxies == "" {
		rawProxies = domain.DefaultTrustedProxies
	}
	proxies, err := parseTrustedProxies(rawProxies)
	if err != nil {
		return nil, err
	}

	indexNowKey := get("ZBLOG_INDEXNOW_KEY", "")
	if err := domain.ValidateIndexNowKey(indexNowKey); err != nil {
		return nil, err
	}

	aiBaseURL := strings.TrimRight(get("ZBLOG_AI_BASE_URL", ""), "/")
	if err := domain.ValidateAIBaseURL(aiBaseURL); err != nil {
		return nil, err
	}

	maxUploadMB, err := parseBoundedInt("ZBLOG_MAX_UPLOAD_MB", get("ZBLOG_MAX_UPLOAD_MB", "500"), 500, 1, 2048)
	if err != nil {
		return nil, err
	}

	webpQuality, err := parseBoundedInt("ZBLOG_WEBP_QUALITY", get("ZBLOG_WEBP_QUALITY", "82"), 82, 1, 100)
	if err != nil {
		return nil, err
	}

	logLevel := strings.ToLower(get("ZBLOG_LOG_LEVEL", "info"))
	if logLevel == "" {
		logLevel = "info"
	}
	switch logLevel {
	case "debug", "info", "warn", "error":
	default:
		return nil, domain.NewValidationError("ZBLOG_LOG_LEVEL", "日志级别仅支持 debug、info、warn 或 error")
	}

	tz := get("TZ", "Asia/Shanghai")
	if tz == "" {
		tz = "Asia/Shanghai"
	}

	adminPassword := ""
	if v, ok := lookup("ZBLOG_ADMIN_PASSWORD"); ok {
		adminPassword = v
	}

	allowPrivateOutbound := parseBoolFlag(get("ZBLOG_ALLOW_PRIVATE_OUTBOUND", "false"), false)
	isHTTPS := strings.HasPrefix(siteURL, "https://")
	enableHSTS := isHTTPS && parseBoolFlag(get("ZBLOG_HSTS", "true"), true)

	return &Config{
		SiteURL:              siteURL,
		Addr:                 addr,
		DockerBindHost:       dockerBindHost,
		HostPort:             hostPort,
		RealIPHeader:         realIPHeader,
		DataDir:              dataDir,
		AdminPath:            adminPath,
		AdminUser:             get("ZBLOG_ADMIN_USER", ""),
		AdminPassword:         adminPassword,
		TrustedProxies:        proxies,
		TrustedProxiesFromEnv: trustedProxiesFromEnv,
		IndexNowKey:           indexNowKey,
		AIBaseURL:            aiBaseURL,
		AIAPIKey:             get("ZBLOG_AI_API_KEY", ""),
		AIModel:              get("ZBLOG_AI_MODEL", ""),
		MaxUploadMB:          maxUploadMB,
		WebPQuality:          webpQuality,
		LogLevel:             logLevel,
		TZ:                   tz,
		AllowPrivateOutbound: allowPrivateOutbound,
		EnableHSTS:           enableHSTS,
	}, nil
}

// IsHTTPS 判定站点权威基址是否启用 HTTPS（用于自动决定后台 Cookie Secure 属性）。
func (c *Config) IsHTTPS() bool {
	return strings.HasPrefix(c.SiteURL, "https://")
}

// DBDir 返回 SQLite 数据库目录路径。
func (c *Config) DBDir() string {
	return filepath.Join(c.DataDir, "db")
}

// DBPath 返回 SQLite 主库文件路径。
func (c *Config) DBPath() string {
	return filepath.Join(c.DBDir(), "zblog.db")
}

// ConfigDir 返回本地敏感密钥存储目录路径。
func (c *Config) ConfigDir() string {
	return filepath.Join(c.DataDir, "config")
}

// SecretKeyPath 返回 32 字节本地主密钥文件路径。
func (c *Config) SecretKeyPath() string {
	return filepath.Join(c.ConfigDir(), "secret.key")
}

// UploadsDir 返回公开上传媒体根目录路径。
func (c *Config) UploadsDir() string {
	return filepath.Join(c.DataDir, "uploads")
}

// UploadTmpDir 返回位于公开目录树之外的同卷上传/转码临时区路径。
func (c *Config) UploadTmpDir() string {
	return filepath.Join(c.DataDir, ".tmp", "uploads")
}

// WWWDir 返回 SSG 静态产物总目录路径。
func (c *Config) WWWDir() string {
	return filepath.Join(c.DataDir, "www")
}

// ReleasesDir 返回全量构建双缓冲版本目录路径。
func (c *Config) ReleasesDir() string {
	return filepath.Join(c.WWWDir(), "releases")
}

// CurrentLinkPath 返回当前活跃版本相对软链路径。
func (c *Config) CurrentLinkPath() string {
	return filepath.Join(c.WWWDir(), "current")
}

// WWWTmpDir 返回 SSG 软链切换与 L1 Patch 原子写临时目录路径。
func (c *Config) WWWTmpDir() string {
	return filepath.Join(c.WWWDir(), ".tmp")
}

// MaxUploadBytes 返回单文件上传字节上限。
func (c *Config) MaxUploadBytes() int64 {
	return int64(c.MaxUploadMB) << 20
}

// HealthcheckURL 经 net.SplitHostPort 解析地址与端口后构造本机健康探针地址。
func (c *Config) HealthcheckURL() (string, error) {
	host, port, err := net.SplitHostPort(c.Addr)
	if err != nil {
		return "", err
	}
	switch strings.TrimSpace(host) {
	case "", "0.0.0.0", "*":
		host = "127.0.0.1"
	case "::":
		host = "::1"
	}
	return fmt.Sprintf("http://%s/healthz", net.JoinHostPort(host, port)), nil
}

// IsTrustedProxy 判断直连远端 IP 是否位于配置的信任反代 CIDR 白名单内。
func (c *Config) IsTrustedProxy(addr netip.Addr) bool {
	if c == nil {
		return false
	}
	return domain.IsIPInPrefixes(addr, c.TrustedProxies)
}

// EnsureDataDirs 按设计规范 8.1 节初始化全部持久化子目录。
func (c *Config) EnsureDataDirs() error {
	dirs := []struct {
		path string
		perm os.FileMode
	}{
		{c.DBDir(), 0o750},
		{c.ConfigDir(), 0o700},
		{c.UploadsDir(), 0o750},
		{c.UploadTmpDir(), 0o750},
		{c.ReleasesDir(), 0o750},
		{c.WWWTmpDir(), 0o750},
	}
	for _, d := range dirs {
		if err := os.MkdirAll(d.path, d.perm); err != nil {
			return fmt.Errorf("创建数据目录 %s 失败: %w", d.path, err)
		}
	}
	return nil
}

// CleanTmpDirs 清理上次异常退出可能残留的同卷临时文件（/data/.tmp/uploads 与 /data/www/.tmp）。
func (c *Config) CleanTmpDirs() error {
	for _, dir := range []string{c.UploadTmpDir(), c.WWWTmpDir()} {
		entries, err := os.ReadDir(dir)
		if err != nil {
			if os.IsNotExist(err) {
				continue
			}
			return fmt.Errorf("读取临时目录 %s 失败: %w", dir, err)
		}
		for _, entry := range entries {
			target := filepath.Join(dir, entry.Name())
			if err := os.RemoveAll(target); err != nil {
				return fmt.Errorf("清理临时路径 %s 失败: %w", target, err)
			}
		}
	}
	return nil
}

func parseTrustedProxies(raw string) ([]netip.Prefix, error) {
	prefixes, err := domain.ParseTrustedProxies(raw)
	if err != nil {
		msg := strings.TrimPrefix(err.Error(), domain.SettingTrustedProxies+": ")
		return nil, domain.NewValidationError("ZBLOG_TRUSTED_PROXIES", msg)
	}
	if len(prefixes) == 0 {
		return nil, nil
	}
	return prefixes, nil
}

func parseBoundedInt(field, raw string, fallback, minVal, maxVal int) (int, error) {
	if raw == "" {
		return fallback, nil
	}
	v, err := strconv.Atoi(raw)
	if err != nil || v < minVal || v > maxVal {
		return 0, domain.NewValidationError(field, fmt.Sprintf("须为 %d 到 %d 之间的整数", minVal, maxVal))
	}
	return v, nil
}

func parseBoolFlag(raw string, fallback bool) bool {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "1", "true", "yes", "on":
		return true
	case "0", "false", "no", "off":
		return false
	default:
		return fallback
	}
}
