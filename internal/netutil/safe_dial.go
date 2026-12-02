package netutil

import (
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/netip"
	"syscall"
	"time"
)

var (
	// ErrBlockedOutboundHost 表示出站目标 IP 被安全策略（防 SSRF）拦截。
	ErrBlockedOutboundHost = errors.New("安全策略拦截出站目标地址")

	cgnatPrefix       = netip.MustParsePrefix("100.64.0.0/10")
	linkLocalV4Prefix = netip.MustParsePrefix("169.254.0.0/16")
	benchmarkV4Prefix = netip.MustParsePrefix("198.18.0.0/15")
	thisNetV4Prefix   = netip.MustParsePrefix("0.0.0.0/8")
	reservedV4Prefix  = netip.MustParsePrefix("240.0.0.0/4")
	aliyunMetaPrefix  = netip.MustParsePrefix("100.100.100.200/32")
	awsMetaV6Prefix   = netip.MustParsePrefix("fd00:ec2::254/128")
	nat64WellKnown    = netip.MustParsePrefix("64:ff9b::/96")
	nat64Local        = netip.MustParsePrefix("64:ff9b:1::/48")
	sixToFourPrefix   = netip.MustParsePrefix("2002::/16")
	teredoPrefix      = netip.MustParsePrefix("2001::/32")
	v4MappedPrefix    = netip.MustParsePrefix("::ffff:0:0:0/96")
	discardV6Prefix   = netip.MustParsePrefix("100::/64")
)

// IsBlockedOutboundIP 判断已解析的目标 IP 是否属于被 SSRF 策略拦截的地址范围。
//
// 无条件拦截（即使 allowPrivate == true 也不放行）：
//   - 无效地址、未指定地址（0.0.0.0 / ::）、链路本地/云元数据（169.254.0.0/16 / fe80::/10）、多播地址；
// 当 allowPrivate == false 时额外拦截：
//   - 回环地址（127.0.0.0/8 / ::1）、RFC1918 私网、IPv6 ULA（fc00::/7）、CGNAT（100.64.0.0/10）、基准测试网段（198.18.0.0/15）。
func IsBlockedOutboundIP(addr netip.Addr, allowPrivate bool) bool {
	if !addr.IsValid() {
		return true
	}
	u := addr.Unmap()
	if !u.IsValid() ||
		u.IsUnspecified() ||
		u.IsLinkLocalUnicast() ||
		u.IsLinkLocalMulticast() ||
		u.IsInterfaceLocalMulticast() ||
		u.IsMulticast() {
		return true
	}
	if u.Is4() && (linkLocalV4Prefix.Contains(u) || thisNetV4Prefix.Contains(u) || reservedV4Prefix.Contains(u) || aliyunMetaPrefix.Contains(u)) {
		return true
	}
	if u.Is6() && (awsMetaV6Prefix.Contains(u) || nat64WellKnown.Contains(u) || nat64Local.Contains(u) || sixToFourPrefix.Contains(u) || teredoPrefix.Contains(u) || v4MappedPrefix.Contains(u) || discardV6Prefix.Contains(u)) {
		return true
	}

	if allowPrivate {
		return false
	}

	if u.IsLoopback() || u.IsPrivate() {
		return true
	}
	if u.Is4() && (cgnatPrefix.Contains(u) || benchmarkV4Prefix.Contains(u)) {
		return true
	}
	return false
}

// SafeDialControl 返回在 TCP connect 系统调用前校验真实目标 IP 的 net.Dialer.Control 钩子，
// 防止域名解析到元数据/内网 IP 或通过 DNS 重绑定绕过配置期校验。
func SafeDialControl(allowPrivate bool) func(network, address string, c syscall.RawConn) error {
	return func(_ string, address string, _ syscall.RawConn) error {
		host, _, err := net.SplitHostPort(address)
		if err != nil {
			host = address
		}
		addr, parseErr := netip.ParseAddr(host)
		if parseErr != nil {
			return fmt.Errorf("%w: 非法目标 IP %q", ErrBlockedOutboundHost, host)
		}
		if IsBlockedOutboundIP(addr, allowPrivate) {
			return fmt.Errorf("%w: %s", ErrBlockedOutboundHost, addr.Unmap().String())
		}
		return nil
	}
}

// NewSafeDialer 构造带拨号期 IP 安全校验与超时控制的 *net.Dialer。
func NewSafeDialer(timeout time.Duration, allowPrivate bool) *net.Dialer {
	if timeout <= 0 {
		timeout = 10 * time.Second
	}
	return &net.Dialer{
		Timeout:   timeout,
		KeepAlive: 30 * time.Second,
		Control:   SafeDialControl(allowPrivate),
	}
}

// NewSafeHTTPClient 构造带拨号期 IP 校验与重定向拦截的安全 *http.Client。
func NewSafeHTTPClient(timeout time.Duration, allowPrivate bool, redirectErrMsg string) *http.Client {
	if timeout <= 0 {
		timeout = 10 * time.Second
	}
	if redirectErrMsg == "" {
		redirectErrMsg = "安全策略禁止出站请求自动重定向"
	}
	tlsTimeout := min(timeout, 10*time.Second)
	dialer := NewSafeDialer(timeout, allowPrivate)
	tr := &http.Transport{
		Proxy:                 nil, // 显式禁用环境代理，防止经 HTTP(S)_PROXY 绕过 SafeDialControl。
		DialContext:           dialer.DialContext,
		ForceAttemptHTTP2:     true,
		MaxIdleConns:          32,
		IdleConnTimeout:       60 * time.Second,
		TLSHandshakeTimeout:   tlsTimeout,
		ResponseHeaderTimeout: timeout,
		ExpectContinueTimeout: 1 * time.Second,
	}
	return &http.Client{
		Timeout:   timeout,
		Transport: tr,
		CheckRedirect: func(_ *http.Request, _ []*http.Request) error {
			return errors.New(redirectErrMsg)
		},
	}
}
