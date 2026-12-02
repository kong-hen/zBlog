package auth

import (
	"net/http"
	"net/url"
	"strings"
)

// CSRFOptions 配置 Go 1.25 标准库 http.CrossOriginProtection CSRF 防护中间件。
type CSRFOptions struct {
	// TrustedOrigins 可选的受信任源列表（如 https://blog.example.com），支持传入完整 SiteURL 自动提取源。
	TrustedOrigins []string
	// DenyHandler 自定义拦截响应处理器；为空时返回 403 JSON 错误提示。
	DenyHandler http.Handler
}

// NewCrossOriginProtection 构造配置完毕的 Go 1.25 http.CrossOriginProtection 实例。
func NewCrossOriginProtection(opts CSRFOptions) (*http.CrossOriginProtection, error) {
	cop := http.NewCrossOriginProtection()
	for _, raw := range opts.TrustedOrigins {
		origin := extractOrigin(raw)
		if origin == "" {
			continue
		}
		if err := cop.AddTrustedOrigin(origin); err != nil {
			return nil, err
		}
	}
	if opts.DenyHandler != nil {
		cop.SetDenyHandler(opts.DenyHandler)
	} else {
		cop.SetDenyHandler(http.HandlerFunc(defaultCSRFDenyHandler))
	}
	return cop, nil
}

func defaultCSRFDenyHandler(w http.ResponseWriter, _ *http.Request) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(http.StatusForbidden)
	_, _ = w.Write([]byte(`{"error":"跨站请求已被安全策略拦截"}`))
}

func extractOrigin(raw string) string {
	s := strings.TrimSpace(raw)
	if s == "" {
		return ""
	}
	u, err := url.Parse(s)
	if err != nil || u.Scheme == "" || u.Host == "" {
		return s
	}
	return strings.ToLower(u.Scheme) + "://" + strings.ToLower(u.Host)
}
