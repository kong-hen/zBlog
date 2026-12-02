package web

import (
	"context"
	"log/slog"
	"net"
	"net/http"
	"net/netip"
	"runtime/debug"
	"strings"
	"time"

	"zblog/internal/config"
	"zblog/internal/domain"
)

type ctxKey int

const (
	ctxKeyRealIP ctxKey = iota + 1
)

// RealIPFromContext 从请求上下文读取经 TrustedProxyRealIP 解析后的真实客户端 IP。
func RealIPFromContext(ctx context.Context) string {
	if ctx == nil {
		return ""
	}
	if v, ok := ctx.Value(ctxKeyRealIP).(string); ok {
		return v
	}
	return ""
}

type recoveryResponseWriter struct {
	http.ResponseWriter
	wroteHeader bool
}

func (rw *recoveryResponseWriter) WriteHeader(code int) {
	rw.wroteHeader = true
	rw.ResponseWriter.WriteHeader(code)
}

func (rw *recoveryResponseWriter) Write(p []byte) (int, error) {
	rw.wroteHeader = true
	return rw.ResponseWriter.Write(p)
}

func (rw *recoveryResponseWriter) Unwrap() http.ResponseWriter {
	return rw.ResponseWriter
}

// RecoveryMiddleware 捕获处理链中未预料的 Panic 并记录堆栈，对外返回通用 500 避免信息泄露。
func RecoveryMiddleware(logger *slog.Logger) func(http.Handler) http.Handler {
	if logger == nil {
		logger = slog.Default()
	}
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			rw := &recoveryResponseWriter{ResponseWriter: w}
			defer func() {
				if rec := recover(); rec != nil {
					if rec == http.ErrAbortHandler {
						panic(http.ErrAbortHandler)
					}
					logger.Error("HTTP 请求发生 Panic",
						"panic", rec,
						"method", r.Method,
						"path", r.URL.Path,
						"stack", string(debug.Stack()),
					)
					if !rw.wroteHeader {
						http.Error(rw, "服务器内部错误", http.StatusInternalServerError)
					}
				}
			}()
			next.ServeHTTP(rw, r)
		})
	}
}

// TrustedProxyRealIPMiddlewareWithResolvers 支持动态解析当前配置的用户真实 IP 请求头与信任反代 CIDR 白名单。
func TrustedProxyRealIPMiddlewareWithResolvers(cfg *config.Config, headerFn func() string, proxiesFn func() []netip.Prefix) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			preferredHeader := ""
			if headerFn != nil {
				preferredHeader = headerFn()
			}
			var trustedPrefixes []netip.Prefix
			if proxiesFn != nil {
				trustedPrefixes = proxiesFn()
			}
			realIP := extractRealIPWithResolvers(cfg, r, preferredHeader, trustedPrefixes)
			ctx := context.WithValue(r.Context(), ctxKeyRealIP, realIP)
			next.ServeHTTP(w, r.WithContext(ctx))
		})
	}
}

func extractRealIPWithResolvers(cfg *config.Config, r *http.Request, preferredHeader string, trustedPrefixes []netip.Prefix) string {
	remoteAddr := parseRemoteAddr(r.RemoteAddr)
	if !remoteAddr.IsValid() {
		return strings.TrimSpace(r.RemoteAddr)
	}

	if trustedPrefixes == nil && cfg != nil {
		trustedPrefixes = cfg.TrustedProxies
	}
	isTrusted := func(addr netip.Addr) bool {
		return domain.IsIPInPrefixes(addr, trustedPrefixes)
	}

	// 直连来源不在信任反代 CIDR 白名单内，无条件锁定为直连 IP 并忽略一切代理头。
	if !isTrusted(remoteAddr) {
		return remoteAddr.String()
	}

	// 多跳头扫描仅跳过具体反代网段，忽略 0.0.0.0/0 与 ::/0 通配网段以防扫穿到客户端伪造值。
	specificTrusted := domain.FilterSpecificPrefixes(trustedPrefixes)
	isSpecificProxy := func(addr netip.Addr) bool {
		return domain.IsIPInPrefixes(addr, specificTrusted)
	}

	preferred := domain.NormalizeRealIPHeader(preferredHeader)
	if !strings.EqualFold(preferred, "X-Forwarded-For") {
		if ip, ok := extractIPFromHeaderValues(r.Header.Values(preferred), isSpecificProxy); ok {
			return ip.String()
		}
	}

	// 1. 回退扫描全部 X-Forwarded-For 行并从右向左取最右侧首个不在具体信任反代网段内的合法 IP。
	var rightmostValidXFF netip.Addr
	if xff := strings.TrimSpace(strings.Join(r.Header.Values("X-Forwarded-For"), ",")); xff != "" {
		parts := strings.Split(xff, ",")
		for i := len(parts) - 1; i >= 0; i-- {
			addr := parseCleanIP(parts[i])
			if !addr.IsValid() {
				continue
			}
			if !rightmostValidXFF.IsValid() {
				rightmostValidXFF = addr
			}
			if !isSpecificProxy(addr) {
				return addr.String()
			}
		}
	}

	// 2. 不隐式采信未配置的 CF-Connecting-IP / X-Real-IP；若 XFF 全在具体信任网段内则取最右合法跳，否则兜底直连 remoteAddr。
	if rightmostValidXFF.IsValid() {
		return rightmostValidXFF.String()
	}
	return remoteAddr.String()
}

func extractIPFromHeaderValues(values []string, isSpecificProxy func(netip.Addr) bool) (netip.Addr, bool) {
	raw := strings.TrimSpace(strings.Join(values, ","))
	if raw == "" {
		return netip.Addr{}, false
	}
	parts := strings.Split(raw, ",")
	var rightmostValid netip.Addr
	for i := len(parts) - 1; i >= 0; i-- {
		addr := parseCleanIP(parts[i])
		if !addr.IsValid() {
			continue
		}
		if !rightmostValid.IsValid() {
			rightmostValid = addr
		}
		if isSpecificProxy == nil || !isSpecificProxy(addr) {
			return addr, true
		}
	}
	if rightmostValid.IsValid() {
		return rightmostValid, true
	}
	return netip.Addr{}, false
}

func parseRemoteAddr(remoteAddr string) netip.Addr {
	raw := strings.TrimSpace(remoteAddr)
	if raw == "" {
		return netip.Addr{}
	}
	if host, _, err := net.SplitHostPort(raw); err == nil {
		return parseCleanIP(host)
	}
	return parseCleanIP(raw)
}

func parseCleanIP(raw string) netip.Addr {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return netip.Addr{}
	}
	s := strings.Trim(trimmed, "[]")
	if addr, err := netip.ParseAddr(s); err == nil {
		return addr.Unmap()
	}
	if ap, err := netip.ParseAddrPort(trimmed); err == nil {
		return ap.Addr().Unmap()
	}
	return netip.Addr{}
}

type statusRecorder struct {
	http.ResponseWriter
	status int
	bytes  int64
}

func (sr *statusRecorder) WriteHeader(code int) {
	if sr.status == 0 {
		sr.status = code
		sr.ResponseWriter.WriteHeader(code)
	}
}

func (sr *statusRecorder) Write(p []byte) (int, error) {
	if sr.status == 0 {
		sr.WriteHeader(http.StatusOK)
	}
	n, err := sr.ResponseWriter.Write(p)
	sr.bytes += int64(n)
	return n, err
}

// Unwrap 允许标准库 http.ResponseController 访问底层 ResponseWriter。
func (sr *statusRecorder) Unwrap() http.ResponseWriter {
	return sr.ResponseWriter
}

// AccessLogMiddleware 记录结构化访问日志（跳过正常 200 健康探针以降低日志噪音）。
func AccessLogMiddleware(logger *slog.Logger) func(http.Handler) http.Handler {
	if logger == nil {
		logger = slog.Default()
	}
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			start := time.Now()
			rec := &statusRecorder{ResponseWriter: w}
			panicked := true
			defer func() {
				status := rec.status
				if status == 0 {
					if panicked {
						status = http.StatusInternalServerError
					} else {
						status = http.StatusOK
					}
				}
				if r.URL.Path == "/healthz" && status == http.StatusOK {
					return
				}

				level := slog.LevelInfo
				if status >= 500 {
					level = slog.LevelError
				} else if status >= 400 && status != http.StatusNotFound {
					level = slog.LevelWarn
				}
				logger.Log(r.Context(), level, "http_access",
					"method", r.Method,
					"path", r.URL.Path,
					"status", status,
					"bytes", rec.bytes,
					"duration_ms", time.Since(start).Milliseconds(),
					"real_ip", RealIPFromContext(r.Context()),
					"ua", r.UserAgent(),
				)
			}()
			next.ServeHTTP(rec, r)
			panicked = false
		})
	}
}

// TrafficObserveMiddleware 无阻塞观测搜索引擎蜘蛛与 AI 爬虫 HTTP 请求（含 200/304/4xx/5xx），零请求期写库。
func TrafficObserveMiddleware(traffic domain.TrafficCollector) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		if traffic == nil {
			return next
		}
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Method != http.MethodGet && r.Method != http.MethodHead {
				next.ServeHTTP(w, r)
				return
			}
			start := time.Now()
			rec := &statusRecorder{ResponseWriter: w}
			panicked := true
			defer func() {
				status := rec.status
				if status == 0 {
					if panicked {
						status = http.StatusInternalServerError
					} else {
						status = http.StatusOK
					}
				}
				traffic.RecordCrawlerHit(domain.CrawlerHitInput{
					Method:     r.Method,
					Path:       r.URL.Path,
					StatusCode: status,
					ClientIP:   RealIPFromContext(r.Context()),
					UserAgent:  r.UserAgent(),
					DurationMs: time.Since(start).Milliseconds(),
					OccurredAt: time.Time{}, // 交由 TrafficCollector 内部统一采样时钟，支持测试确定性注入
				})
			}()
			next.ServeHTTP(rec, r)
			panicked = false
		})
	}
}

// SecurityHeadersMiddlewareWithConfig 全局注入基础安全响应头，并在启用 HTTPS+HSTS 时下发 HSTS。
func SecurityHeadersMiddlewareWithConfig(cfg *config.Config) func(http.Handler) http.Handler {
	enableHSTS := cfg != nil && cfg.IsHTTPS() && cfg.EnableHSTS
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			h := w.Header()
			h.Set("X-Content-Type-Options", "nosniff")
			h.Set("Referrer-Policy", "strict-origin-when-cross-origin")
			h.Set("X-Frame-Options", "SAMEORIGIN")
			if enableHSTS {
				h.Set("Strict-Transport-Security", "max-age=31536000; includeSubDomains")
			}
			next.ServeHTTP(w, r)
		})
	}
}
