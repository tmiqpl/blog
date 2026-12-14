// Package proxy 解析反向代理传入的客户端地址与协议。
//
// 只有在明确配置了受信代理时才读取 X-Forwarded-For / X-Forwarded-Proto，
// 否则这两个头完全由客户端控制，直接采信会让限流被绕过、
// 或让 Cookie 的 Secure 标记被随意操纵。
package proxy

import (
	"fmt"
	"net"
	"net/http"
	"strings"
)

// Config 保存受信代理网段。零值（或 nil）表示不信任任何代理。
type Config struct {
	trusted []*net.IPNet
}

// New 解析逗号分隔的 IP / CIDR 列表，例如 "127.0.0.1, 10.0.0.0/8"。
// 空字符串表示不信任任何代理，此时行为与直连一致。
func New(raw string) (*Config, error) {
	c := &Config{}
	for _, part := range strings.Split(raw, ",") {
		part = strings.TrimSpace(part)
		if part == "" {
			continue
		}

		if strings.Contains(part, "/") {
			_, network, err := net.ParseCIDR(part)
			if err != nil {
				return nil, fmt.Errorf("受信代理网段 %q 不合法: %w", part, err)
			}
			c.trusted = append(c.trusted, network)
			continue
		}

		ip := net.ParseIP(part)
		if ip == nil {
			return nil, fmt.Errorf("受信代理地址 %q 不合法", part)
		}
		bits := 32
		if ip.To4() == nil {
			bits = 128
		}
		c.trusted = append(c.trusted, &net.IPNet{IP: ip, Mask: net.CIDRMask(bits, bits)})
	}
	return c, nil
}

// IsTrusted 判断请求是否来自受信代理。
func (c *Config) IsTrusted(r *http.Request) bool {
	if c == nil || len(c.trusted) == 0 || r == nil {
		return false
	}
	ip := remoteIP(r)
	if ip == nil {
		return false
	}
	for _, network := range c.trusted {
		if network.Contains(ip) {
			return true
		}
	}
	return false
}

// ClientIP 返回用于限流的客户端地址。
//
// 直连或非受信来源一律取 TCP 层的 RemoteAddr；
// 只有来源是受信代理时，才从 X-Forwarded-For 的右往左跳过受信代理，
// 取第一个非受信地址（最右侧的那一跳是最近一次代理追加的，无法伪造）。
func (c *Config) ClientIP(r *http.Request) string {
	if r == nil {
		return "unknown"
	}

	ip := remoteIP(r)
	if !c.IsTrusted(r) {
		if ip == nil {
			return "unknown"
		}
		return ip.String()
	}

	hops := forwardedFor(r)
	for i := len(hops) - 1; i >= 0; i-- {
		hop := net.ParseIP(hops[i])
		if hop == nil {
			// 链里出现非法值时不再继续相信左边的部分
			break
		}
		if !c.contains(hop) {
			return hop.String()
		}
		ip = hop
	}
	if ip == nil {
		return "unknown"
	}
	return ip.String()
}

// IsHTTPS 判断请求是否经由 HTTPS 到达。
// 直连看 TLS 状态；经受信代理时看 X-Forwarded-Proto。
func (c *Config) IsHTTPS(r *http.Request) bool {
	if r == nil {
		return false
	}
	if r.TLS != nil {
		return true
	}
	if !c.IsTrusted(r) {
		return false
	}
	proto, _, _ := strings.Cut(r.Header.Get("X-Forwarded-Proto"), ",")
	return strings.EqualFold(strings.TrimSpace(proto), "https")
}

func (c *Config) contains(ip net.IP) bool {
	for _, network := range c.trusted {
		if network.Contains(ip) {
			return true
		}
	}
	return false
}

// remoteIP 取出 TCP 层的对端地址。
func remoteIP(r *http.Request) net.IP {
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		host = r.RemoteAddr
	}
	return net.ParseIP(strings.Trim(host, "[]"))
}

// forwardedFor 解析 X-Forwarded-For，按出现顺序返回各跳地址。
func forwardedFor(r *http.Request) []string {
	var hops []string
	for _, line := range r.Header.Values("X-Forwarded-For") {
		for _, part := range strings.Split(line, ",") {
			if part = strings.TrimSpace(part); part != "" {
				hops = append(hops, part)
			}
		}
	}
	return hops
}
