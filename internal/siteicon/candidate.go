package siteicon

import (
	"errors"
	"fmt"
	"net/netip"
	"net/url"
	"strings"
	"unicode"
)

// ErrBlocked indicates that a target URL, resolved address, or redirect was
// rejected by the public-network fetch policy.
var ErrBlocked = errors.New("目标地址不符合公网获取策略")

const maxURLLength = 8192

var (
	errBlockedEmpty       = blockedReason("地址为空")
	errBlockedFormat      = blockedReason("地址格式无效")
	errBlockedScheme      = blockedReason("仅允许 HTTP 或 HTTPS 协议")
	errBlockedCredentials = blockedReason("地址不能包含凭据")
	errBlockedPort        = blockedReason("仅允许 HTTP 80 或 HTTPS 443 端口")
	errBlockedHost        = blockedReason("主机名无效或属于本地地址")
	errBlockedAddress     = blockedReason("目标地址不属于公网范围")
	errBlockedRedirect    = blockedReason("不允许跟随重定向")
)

func blockedReason(reason string) error {
	return fmt.Errorf("%w：%s", ErrBlocked, reason)
}

var (
	blockedIPv4Prefixes = mustParsePrefixes(
		"0.0.0.0/8",       // RFC 1122 "this host on this network"
		"10.0.0.0/8",      // RFC 1918 private
		"100.64.0.0/10",   // RFC 6598 shared address space (CGNAT)
		"127.0.0.0/8",     // RFC 1122 loopback
		"169.254.0.0/16",  // RFC 3927 link-local
		"172.16.0.0/12",   // RFC 1918 private
		"192.0.0.0/24",    // RFC 6890 IETF protocol assignments
		"192.0.2.0/24",    // RFC 5737 TEST-NET-1 documentation
		"192.88.99.0/24",  // RFC 7526 deprecated 6to4 relay anycast
		"192.168.0.0/16",  // RFC 1918 private
		"198.18.0.0/15",   // RFC 2544 benchmarking
		"198.51.100.0/24", // RFC 5737 TEST-NET-2 documentation
		"203.0.113.0/24",  // RFC 5737 TEST-NET-3 documentation
		"224.0.0.0/4",     // RFC 5771 multicast
		"240.0.0.0/4",     // RFC 1112 reserved and broadcast
	)
	ipv6GlobalUnicast   = netip.MustParsePrefix("2000::/3")
	blockedIPv6Prefixes = mustParsePrefixes(
		"2001::/23",     // RFC 2928 IETF protocol assignments (Teredo, benchmarking, ORCHID)
		"2001:db8::/32", // RFC 3849 documentation
		"2002::/16",     // RFC 3056 6to4
		"3fff::/20",     // RFC 9637 documentation
	)
	blockedLocalSuffixes = []string{
		"localhost",
		"local",
		"localdomain",
		"internal",
		"arpa",
		"lan",
		"home",
		"corp",
		"intranet",
		"private",
		"invalid",
		"alt",
		"onion",
	}
)

func mustParsePrefixes(raw ...string) []netip.Prefix {
	out := make([]netip.Prefix, len(raw))
	for i, s := range raw {
		out[i] = netip.MustParsePrefix(s)
	}
	return out
}

type parsedTarget struct {
	canonicalURL string
	scheme       string
	host         string     // canonical bare host (unbracketed IP or normalized ASCII domain)
	port         string     // "80" or "443"
	literalIP    netip.Addr // valid when host is a literal IP
}

// Candidate returns a groupable canonical request URL from either the saved
// iconURL or, when iconURL is empty, the bookmarkURL's root /favicon.ico.
// It only performs static validation and never performs DNS or network I/O.
func Candidate(bookmarkURL, iconURL string) (string, error) {
	if len(iconURL) > maxURLLength || strings.ContainsFunc(iconURL, unicode.IsControl) {
		return "", errBlockedFormat
	}
	iconURL = strings.TrimSpace(iconURL)
	if iconURL != "" {
		target, err := parseTarget(iconURL, false)
		if err != nil {
			return "", err
		}
		return target.canonicalURL, nil
	}
	if len(bookmarkURL) > maxURLLength || strings.ContainsFunc(bookmarkURL, unicode.IsControl) {
		return "", errBlockedFormat
	}
	bookmarkURL = strings.TrimSpace(bookmarkURL)
	if bookmarkURL == "" {
		return "", errBlockedEmpty
	}
	target, err := parseTarget(bookmarkURL, true)
	if err != nil {
		return "", err
	}
	return target.canonicalURL, nil
}

func parseTarget(raw string, rootFavicon bool) (*parsedTarget, error) {
	if len(raw) > maxURLLength || strings.ContainsFunc(raw, unicode.IsControl) {
		return nil, errBlockedFormat
	}
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return nil, errBlockedEmpty
	}
	parsed, err := url.Parse(raw)
	if err != nil || parsed.Opaque != "" {
		return nil, errBlockedFormat
	}

	scheme := strings.ToLower(parsed.Scheme)
	var defaultPort string
	switch scheme {
	case "http":
		defaultPort = "80"
	case "https":
		defaultPort = "443"
	default:
		return nil, errBlockedScheme
	}

	if parsed.User != nil {
		return nil, errBlockedCredentials
	}
	if parsed.Host == "" || strings.HasSuffix(parsed.Host, ":") {
		return nil, errBlockedHost
	}

	port := parsed.Port()
	if port != "" && port != defaultPort {
		return nil, errBlockedPort
	}

	rawHost := parsed.Hostname()
	if rawHost == "" {
		return nil, errBlockedHost
	}

	hostLower := strings.ToLower(rawHost)
	var (
		canonicalHost string
		hostForURL    string
		literalIP     netip.Addr
	)

	if addr, err := netip.ParseAddr(hostLower); err == nil {
		if addr.Zone() != "" {
			return nil, errBlockedAddress
		}
		normalized, ok := normalizePublicAddr(addr)
		if !ok {
			return nil, errBlockedAddress
		}
		literalIP = normalized
		canonicalHost = normalized.String()
		if normalized.Is6() {
			hostForURL = "[" + canonicalHost + "]"
		} else {
			hostForURL = canonicalHost
		}
	} else {
		domain, err := normalizePublicDomain(hostLower)
		if err != nil {
			return nil, err
		}
		canonicalHost = domain
		hostForURL = domain
	}

	out := &url.URL{
		Scheme: scheme,
		Host:   hostForURL,
	}
	if rootFavicon {
		out.Path = "/favicon.ico"
	} else {
		if parsed.Path == "" {
			out.Path = "/"
		} else {
			out.Path = parsed.Path
			out.RawPath = parsed.RawPath
		}
		out.RawQuery = parsed.RawQuery
	}

	return &parsedTarget{
		canonicalURL: out.String(),
		scheme:       scheme,
		host:         canonicalHost,
		port:         defaultPort,
		literalIP:    literalIP,
	}, nil
}

func normalizePublicAddr(addr netip.Addr) (netip.Addr, bool) {
	if !addr.IsValid() || addr.Zone() != "" {
		return netip.Addr{}, false
	}
	if addr.Is4In6() {
		addr = addr.Unmap()
	}
	if !isPublicAddr(addr) {
		return netip.Addr{}, false
	}
	return addr, true
}

func isPublicAddr(addr netip.Addr) bool {
	if !addr.IsValid() || addr.Zone() != "" {
		return false
	}
	if addr.Is4In6() {
		addr = addr.Unmap()
	}
	if !addr.IsGlobalUnicast() ||
		addr.IsPrivate() ||
		addr.IsLoopback() ||
		addr.IsLinkLocalUnicast() ||
		addr.IsLinkLocalMulticast() ||
		addr.IsMulticast() ||
		addr.IsUnspecified() ||
		addr.IsInterfaceLocalMulticast() {
		return false
	}
	if addr.Is4() {
		for _, prefix := range blockedIPv4Prefixes {
			if prefix.Contains(addr) {
				return false
			}
		}
		return true
	}
	if !ipv6GlobalUnicast.Contains(addr) {
		return false
	}
	for _, prefix := range blockedIPv6Prefixes {
		if prefix.Contains(addr) {
			return false
		}
	}
	return true
}

func normalizePublicDomain(host string) (string, error) {
	if host == "" || strings.HasPrefix(host, ".") || strings.HasSuffix(host, "..") {
		return "", errBlockedHost
	}
	host = strings.TrimSuffix(host, ".")
	if host == "" || len(host) > 253 {
		return "", errBlockedHost
	}
	labels := strings.Split(host, ".")
	if len(labels) < 2 {
		return "", errBlockedHost
	}
	for _, label := range labels {
		if !isValidDNSLabel(label) {
			return "", errBlockedHost
		}
	}
	tld := labels[len(labels)-1]
	if !isValidPublicTLD(tld) {
		return "", errBlockedHost
	}
	for _, suffix := range blockedLocalSuffixes {
		if tld == suffix {
			return "", errBlockedHost
		}
	}
	return host, nil
}

func isValidDNSLabel(label string) bool {
	if len(label) == 0 || len(label) > 63 {
		return false
	}
	if label[0] == '-' || label[len(label)-1] == '-' {
		return false
	}
	for i := 0; i < len(label); i++ {
		c := label[i]
		if !((c >= 'a' && c <= 'z') || (c >= '0' && c <= '9') || c == '-') {
			return false
		}
	}
	return true
}

func isValidPublicTLD(tld string) bool {
	if strings.HasPrefix(tld, "xn--") {
		return len(tld) >= 5 && isValidDNSLabel(tld)
	}
	if len(tld) < 2 {
		return false
	}
	for i := 0; i < len(tld); i++ {
		c := tld[i]
		if c < 'a' || c > 'z' {
			return false
		}
	}
	return true
}
