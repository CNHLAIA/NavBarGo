package siteicon

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"io"
	"mime"
	"net"
	"net/http"
	"net/netip"
	"strings"
	"time"
)

const defaultFetchTimeout = 5 * time.Second

type timeoutError struct {
	msg string
}

func (e timeoutError) Error() string   { return e.msg }
func (e timeoutError) Unwrap() error   { return context.DeadlineExceeded }
func (e timeoutError) Timeout() bool   { return true }
func (e timeoutError) Temporary() bool { return true }

type canceledError struct {
	msg string
}

func (e canceledError) Error() string { return e.msg }
func (e canceledError) Unwrap() error { return context.Canceled }

var (
	errDNSFailed          = errors.New("域名解析失败")
	errFetchTimeout       = timeoutError{msg: "获取图标超时"}
	errFetchCanceled      = canceledError{msg: "获取图标已取消"}
	errNetworkFailed      = errors.New("网络连接失败")
	errTLSFailed          = errors.New("目标站点证书校验失败")
	errAuthRequired       = errors.New("目标站点需要身份认证")
	errHTTPStatus         = errors.New("目标站点未返回有效图片响应")
	errCompressedResponse = errors.New("拒绝压缩编码的图标响应")
	errUnsupportedMedia   = errors.New("响应内容类型不是受支持的图片")
)

var allowedImageMediaTypes = map[string]bool{
	"image/png":                true,
	"image/jpeg":               true,
	"image/jpg":                true,
	"image/gif":                true,
	"image/webp":               true,
	"image/x-icon":             true,
	"image/vnd.microsoft.icon": true,
	"image/ico":                true,
	"image/icon":               true,
}

type ipResolver interface {
	LookupNetIP(ctx context.Context, network, host string) ([]netip.Addr, error)
}

type dialFunc func(ctx context.Context, network, addr string) (net.Conn, error)

type fetcher struct {
	resolver  ipResolver
	dial      dialFunc
	tlsConfig *tls.Config
	timeout   time.Duration
}

var defaultFetcher = newDefaultFetcher()

func newDefaultFetcher() *fetcher {
	dialer := &net.Dialer{
		Timeout:   defaultFetchTimeout,
		KeepAlive: -1,
	}
	return &fetcher{
		resolver: net.DefaultResolver,
		dial:     dialer.DialContext,
		timeout:  defaultFetchTimeout,
	}
}

// Fetch retrieves a site icon from candidate under strict public-network,
// no-redirect, no-credential, timeout, and size policies, and returns a
// validated, resized, re-encoded PNG image.
// Policy rejections (including disallowed addresses, mixed DNS results, and
// redirects) wrap ErrBlocked. Returned errors never include URLs or credentials.
func Fetch(ctx context.Context, candidate string) ([]byte, error) {
	return defaultFetcher.fetch(ctx, candidate)
}

func (f *fetcher) fetch(ctx context.Context, candidate string) ([]byte, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	target, err := parseTarget(candidate, false)
	if err != nil {
		return nil, err
	}

	timeout := f.timeout
	if timeout <= 0 {
		timeout = defaultFetchTimeout
	}
	fetchCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	verifiedIPs, err := f.resolveVerifiedIPs(fetchCtx, target)
	if err != nil {
		return nil, err
	}

	tlsCfg := &tls.Config{
		MinVersion: tls.VersionTLS12,
	}
	if f.tlsConfig != nil {
		tlsCfg = f.tlsConfig.Clone()
		tlsCfg.InsecureSkipVerify = false
		if tlsCfg.MinVersion < tls.VersionTLS12 {
			tlsCfg.MinVersion = tls.VersionTLS12
		}
	}

	transport := &http.Transport{
		Proxy:                 nil, // Never read HTTP_PROXY/HTTPS_PROXY environment variables.
		DisableCompression:    true,
		DisableKeepAlives:     true,
		MaxIdleConns:          -1,
		ForceAttemptHTTP2:     false,
		TLSClientConfig:       tlsCfg,
		ResponseHeaderTimeout: timeout,
		TLSHandshakeTimeout:   timeout,
		DialContext: func(dialCtx context.Context, network, addr string) (net.Conn, error) {
			return f.dialPinned(dialCtx, network, addr, target, verifiedIPs)
		},
	}
	defer transport.CloseIdleConnections()

	client := &http.Client{
		Transport: transport,
		Jar:       nil,
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}

	req, err := http.NewRequestWithContext(fetchCtx, http.MethodGet, target.canonicalURL, nil)
	if err != nil {
		return nil, errBlockedFormat
	}
	req.Header.Set("Accept", "image/png,image/jpeg,image/gif,image/webp,image/x-icon,image/vnd.microsoft.icon")
	req.Header.Set("Accept-Encoding", "identity")
	req.Header.Set("User-Agent", "NavBarGo/1.0")

	resp, err := client.Do(req)
	if err != nil {
		return nil, classifyFetchError(fetchCtx, err)
	}
	defer resp.Body.Close()

	if resp.StatusCode >= 300 && resp.StatusCode < 400 {
		return nil, errBlockedRedirect
	}
	if resp.StatusCode == http.StatusUnauthorized ||
		resp.StatusCode == http.StatusProxyAuthRequired ||
		resp.Header.Get("WWW-Authenticate") != "" ||
		resp.Header.Get("Proxy-Authenticate") != "" {
		return nil, errAuthRequired
	}
	if resp.StatusCode != http.StatusOK {
		return nil, errHTTPStatus
	}
	if hasDisallowedEncoding(resp.Header.Values("Content-Encoding")) {
		return nil, errCompressedResponse
	}
	if !isAllowedContentType(resp.Header.Get("Content-Type")) {
		return nil, errUnsupportedMedia
	}
	if resp.ContentLength > maxInputBytes {
		return nil, errImageTooLarge
	}

	raw, err := io.ReadAll(io.LimitReader(resp.Body, maxInputBytes+1))
	if err != nil {
		return nil, classifyFetchError(fetchCtx, err)
	}
	if len(raw) > maxInputBytes {
		return nil, errImageTooLarge
	}

	return Normalize(raw)
}

func (f *fetcher) resolveVerifiedIPs(ctx context.Context, target *parsedTarget) ([]netip.Addr, error) {
	if target.literalIP.IsValid() {
		ip, ok := normalizePublicAddr(target.literalIP)
		if !ok {
			return nil, errBlockedAddress
		}
		return []netip.Addr{ip}, nil
	}

	addrs, err := f.resolver.LookupNetIP(ctx, "ip", target.host)
	if err != nil {
		if errors.Is(ctx.Err(), context.DeadlineExceeded) || errors.Is(err, context.DeadlineExceeded) {
			return nil, errFetchTimeout
		}
		if errors.Is(ctx.Err(), context.Canceled) || errors.Is(err, context.Canceled) {
			return nil, errFetchCanceled
		}
		return nil, errDNSFailed
	}
	if len(addrs) == 0 {
		return nil, errDNSFailed
	}

	verified := make([]netip.Addr, 0, len(addrs))
	seen := make(map[netip.Addr]bool, len(addrs))
	for _, rawAddr := range addrs {
		ip, ok := normalizePublicAddr(rawAddr)
		if !ok {
			// Reject the entire candidate if any resolved address is non-public (no mixed resolution).
			return nil, errBlockedAddress
		}
		if !seen[ip] {
			seen[ip] = true
			verified = append(verified, ip)
		}
	}
	if len(verified) == 0 {
		return nil, errDNSFailed
	}
	return verified, nil
}

func (f *fetcher) dialPinned(ctx context.Context, network, addr string, target *parsedTarget, verifiedIPs []netip.Addr) (net.Conn, error) {
	switch network {
	case "tcp", "tcp4", "tcp6":
	default:
		return nil, errBlockedFormat
	}
	reqHost, reqPort, err := net.SplitHostPort(addr)
	if err != nil || !strings.EqualFold(reqHost, target.host) || reqPort != target.port {
		return nil, errBlockedAddress
	}

	var lastErr error
	for _, ip := range verifiedIPs {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		if !isPublicAddr(ip) {
			return nil, errBlockedAddress
		}
		dialAddr := net.JoinHostPort(ip.String(), target.port)
		conn, dialErr := f.dial(ctx, "tcp", dialAddr)
		if dialErr == nil {
			return conn, nil
		}
		lastErr = dialErr
	}
	if lastErr != nil {
		return nil, lastErr
	}
	return nil, errNetworkFailed
}

func hasDisallowedEncoding(values []string) bool {
	for _, header := range values {
		for _, part := range strings.Split(header, ",") {
			token := strings.ToLower(strings.TrimSpace(part))
			if token != "" && token != "identity" {
				return true
			}
		}
	}
	return false
}

func isAllowedContentType(raw string) bool {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return false
	}
	mediaType, _, err := mime.ParseMediaType(raw)
	if err != nil {
		return false
	}
	return allowedImageMediaTypes[strings.ToLower(mediaType)]
}

func classifyFetchError(ctx context.Context, err error) error {
	if errors.Is(err, ErrBlocked) {
		return err
	}
	if errors.Is(ctx.Err(), context.DeadlineExceeded) || errors.Is(err, context.DeadlineExceeded) {
		return errFetchTimeout
	}
	if errors.Is(ctx.Err(), context.Canceled) || errors.Is(err, context.Canceled) {
		return errFetchCanceled
	}
	var netErr net.Error
	if errors.As(err, &netErr) && netErr.Timeout() {
		return errFetchTimeout
	}
	var (
		certVerifyErr *tls.CertificateVerificationError
		unknownAuth   x509.UnknownAuthorityError
		hostErr       x509.HostnameError
		invalidCert   x509.CertificateInvalidError
		recordErr     tls.RecordHeaderError
	)
	if errors.As(err, &certVerifyErr) ||
		errors.As(err, &unknownAuth) ||
		errors.As(err, &hostErr) ||
		errors.As(err, &invalidCert) ||
		errors.As(err, &recordErr) {
		return errTLSFailed
	}
	return errNetworkFailed
}
