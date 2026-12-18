package siteicon

import (
	"bufio"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"errors"
	"image/color"
	"io"
	"log"
	"math/big"
	"net"
	"net/http"
	"net/netip"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

type stubResolver struct {
	fn    func(ctx context.Context, host string) ([]netip.Addr, error)
	calls atomic.Int32
}

func (r *stubResolver) LookupNetIP(ctx context.Context, network, host string) ([]netip.Addr, error) {
	r.calls.Add(1)
	return r.fn(ctx, host)
}

type recordedRequest struct {
	dialAddr   string
	serverName string
	method     string
	host       string
	uri        string
	headers    http.Header
}

type mockTransportHarness struct {
	mu       sync.Mutex
	dialed   []string
	requests []recordedRequest
	handler  func(w http.ResponseWriter, r *http.Request)
	tlsCert  *tls.Certificate
	rootPool *x509.CertPool
	dialHook func(ctx context.Context, addr string) error
}

func newMockHarness(t *testing.T, dnsNames []string, ips []net.IP, handler func(w http.ResponseWriter, r *http.Request)) *mockTransportHarness {
	t.Helper()
	cert, pool := makeSelfSignedCert(t, dnsNames, ips)
	return &mockTransportHarness{
		handler:  handler,
		tlsCert:  &cert,
		rootPool: pool,
	}
}

func (h *mockTransportHarness) dial(ctx context.Context, network, addr string) (net.Conn, error) {
	if h.dialHook != nil {
		if err := h.dialHook(ctx, addr); err != nil {
			return nil, err
		}
	}
	h.mu.Lock()
	h.dialed = append(h.dialed, addr)
	h.mu.Unlock()

	clientConn, serverConn := newMemPipe()
	_, port, _ := net.SplitHostPort(addr)

	go h.serveSingleConn(serverConn, addr, port == "443")
	return clientConn, nil
}

const memPipeCap = 64 << 10

type memHalf struct {
	mu       sync.Mutex
	buf      bytes.Buffer
	closed   bool
	notifyCh chan struct{}
	spaceCh  chan struct{}
	readDL   time.Time
}

func newMemHalf() *memHalf {
	return &memHalf{
		notifyCh: make(chan struct{}, 1),
		spaceCh:  make(chan struct{}, 1),
	}
}

func signalChan(ch chan struct{}) {
	select {
	case ch <- struct{}{}:
	default:
	}
}

func (m *memHalf) write(p []byte) (int, error) {
	total := 0
	for len(p) > 0 {
		m.mu.Lock()
		if m.closed {
			m.mu.Unlock()
			return total, io.ErrClosedPipe
		}
		avail := memPipeCap - m.buf.Len()
		if avail > 0 {
			chunk := p
			if len(chunk) > avail {
				chunk = chunk[:avail]
			}
			n, _ := m.buf.Write(chunk)
			total += n
			p = p[n:]
			signalChan(m.notifyCh)
			m.mu.Unlock()
			continue
		}
		ch := m.spaceCh
		m.mu.Unlock()
		<-ch
	}
	return total, nil
}

func (m *memHalf) read(p []byte) (int, error) {
	for {
		m.mu.Lock()
		if m.buf.Len() > 0 {
			n, _ := m.buf.Read(p)
			signalChan(m.spaceCh)
			m.mu.Unlock()
			return n, nil
		}
		if m.closed {
			m.mu.Unlock()
			return 0, io.EOF
		}
		dl := m.readDL
		ch := m.notifyCh
		m.mu.Unlock()

		if !dl.IsZero() {
			wait := time.Until(dl)
			if wait <= 0 {
				return 0, context.DeadlineExceeded
			}
			timer := time.NewTimer(wait)
			select {
			case <-ch:
				timer.Stop()
			case <-timer.C:
				return 0, context.DeadlineExceeded
			}
		} else {
			<-ch
		}
	}
}

func (m *memHalf) close() {
	m.mu.Lock()
	m.closed = true
	signalChan(m.notifyCh)
	signalChan(m.spaceCh)
	m.mu.Unlock()
}

func (m *memHalf) setReadDeadline(t time.Time) {
	m.mu.Lock()
	m.readDL = t
	signalChan(m.notifyCh)
	m.mu.Unlock()
}

type memPipeAddr struct{}

func (memPipeAddr) Network() string { return "mem" }
func (memPipeAddr) String() string  { return "mem" }

type memPipeConn struct {
	in  *memHalf
	out *memHalf
}

func newMemPipe() (net.Conn, net.Conn) {
	aToB := newMemHalf()
	bToA := newMemHalf()
	return &memPipeConn{in: bToA, out: aToB}, &memPipeConn{in: aToB, out: bToA}
}

func (c *memPipeConn) Read(p []byte) (int, error)         { return c.in.read(p) }
func (c *memPipeConn) Write(p []byte) (int, error)        { return c.out.write(p) }
func (c *memPipeConn) Close() error                       { c.in.close(); c.out.close(); return nil }
func (c *memPipeConn) LocalAddr() net.Addr                { return memPipeAddr{} }
func (c *memPipeConn) RemoteAddr() net.Addr               { return memPipeAddr{} }
func (c *memPipeConn) SetDeadline(t time.Time) error      { c.in.setReadDeadline(t); return nil }
func (c *memPipeConn) SetReadDeadline(t time.Time) error  { c.in.setReadDeadline(t); return nil }
func (c *memPipeConn) SetWriteDeadline(t time.Time) error { return nil }

func (h *mockTransportHarness) serveSingleConn(rawConn net.Conn, dialAddr string, useTLS bool) {
	defer rawConn.Close()

	var (
		conn       net.Conn = rawConn
		serverName string
	)
	if useTLS {
		tlsConn := tls.Server(rawConn, &tls.Config{
			Certificates:           []tls.Certificate{*h.tlsCert},
			MinVersion:             tls.VersionTLS12,
			SessionTicketsDisabled: true,
			GetConfigForClient: func(hello *tls.ClientHelloInfo) (*tls.Config, error) {
				serverName = hello.ServerName
				return nil, nil
			},
		})
		if err := tlsConn.Handshake(); err != nil {
			return
		}
		conn = tlsConn
	}

	br := bufio.NewReader(conn)
	req, err := http.ReadRequest(br)
	if err != nil {
		return
	}
	defer req.Body.Close()

	h.mu.Lock()
	h.requests = append(h.requests, recordedRequest{
		dialAddr:   dialAddr,
		serverName: serverName,
		method:     req.Method,
		host:       req.Host,
		uri:        req.RequestURI,
		headers:    req.Header.Clone(),
	})
	h.mu.Unlock()

	rw := newPipeResponseWriter(conn)
	h.handler(rw, req)
	rw.finish()
}

func (h *mockTransportHarness) dialedAddrs() []string {
	h.mu.Lock()
	defer h.mu.Unlock()
	out := make([]string, len(h.dialed))
	copy(out, h.dialed)
	return out
}

func (h *mockTransportHarness) recordedRequests() []recordedRequest {
	h.mu.Lock()
	defer h.mu.Unlock()
	out := make([]recordedRequest, len(h.requests))
	copy(out, h.requests)
	return out
}

type pipeResponseWriter struct {
	conn        net.Conn
	header      http.Header
	status      int
	wroteHeader bool
	chunked     bool
}

func newPipeResponseWriter(conn net.Conn) *pipeResponseWriter {
	return &pipeResponseWriter{
		conn:   conn,
		header: make(http.Header),
		status: http.StatusOK,
	}
}

func (w *pipeResponseWriter) Header() http.Header { return w.header }

func (w *pipeResponseWriter) WriteHeader(code int) {
	if w.wroteHeader {
		return
	}
	w.wroteHeader = true
	w.status = code
	if w.header.Get("Content-Length") == "" {
		w.chunked = true
		w.header.Set("Transfer-Encoding", "chunked")
	}
	w.header.Set("Connection", "close")
	var buf bytes.Buffer
	buf.WriteString("HTTP/1.1 ")
	buf.WriteString(http.StatusText(code))
	// Use standard numeric status line.
	buf.Reset()
	buf.WriteString("HTTP/1.1 ")
	buf.WriteString(statusLine(code))
	buf.WriteString("\r\n")
	_ = w.header.Write(&buf)
	buf.WriteString("\r\n")
	_, _ = w.conn.Write(buf.Bytes())
}

func statusLine(code int) string {
	text := http.StatusText(code)
	if text == "" {
		text = "Status"
	}
	return string([]byte{
		byte('0' + code/100),
		byte('0' + (code/10)%10),
		byte('0' + code%10),
	}) + " " + text
}

func (w *pipeResponseWriter) Write(p []byte) (int, error) {
	if !w.wroteHeader {
		w.WriteHeader(http.StatusOK)
	}
	if len(p) == 0 {
		return 0, nil
	}
	if !w.chunked {
		return w.conn.Write(p)
	}
	var hdr bytes.Buffer
	hdr.WriteString(hexLen(len(p)))
	hdr.WriteString("\r\n")
	if _, err := w.conn.Write(hdr.Bytes()); err != nil {
		return 0, err
	}
	n, err := w.conn.Write(p)
	if err != nil {
		return n, err
	}
	_, err = w.conn.Write([]byte("\r\n"))
	return n, err
}

func (w *pipeResponseWriter) finish() {
	if !w.wroteHeader {
		w.WriteHeader(w.status)
	}
	if w.chunked {
		_, _ = w.conn.Write([]byte("0\r\n\r\n"))
	}
}

func hexLen(n int) string {
	const digits = "0123456789abcdef"
	var buf [16]byte
	i := len(buf)
	for n > 0 {
		i--
		buf[i] = digits[n&0xf]
		n >>= 4
	}
	if i == len(buf) {
		return "0"
	}
	return string(buf[i:])
}

func makeSelfSignedCert(t *testing.T, dnsNames []string, ips []net.IP) (tls.Certificate, *x509.CertPool) {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	tmpl := &x509.Certificate{
		SerialNumber:          big.NewInt(1),
		Subject:               pkix.Name{CommonName: "test"},
		NotBefore:             time.Now().Add(-time.Hour),
		NotAfter:              time.Now().Add(time.Hour),
		KeyUsage:              x509.KeyUsageDigitalSignature | x509.KeyUsageCertSign,
		ExtKeyUsage:           []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
		DNSNames:              dnsNames,
		IPAddresses:           ips,
		IsCA:                  true,
		BasicConstraintsValid: true,
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	parsed, err := x509.ParseCertificate(der)
	if err != nil {
		t.Fatal(err)
	}
	pool := x509.NewCertPool()
	pool.AddCert(parsed)
	return tls.Certificate{
		Certificate: [][]byte{der},
		PrivateKey:  key,
		Leaf:        parsed,
	}, pool
}

func TestFetchPublicIPv4AndIPv6AndPinning(t *testing.T) {
	samplePNG := makePNG(t, 128, 128, color.NRGBA{R: 30, G: 150, B: 240, A: 255})

	t.Run("HTTP IPv4 pins verified IP and strips credentials and proxy", func(t *testing.T) {
		t.Setenv("HTTP_PROXY", "http://127.0.0.1:1")
		t.Setenv("HTTPS_PROXY", "http://127.0.0.1:1")

		h := newMockHarness(t, []string{"cdn.example.com"}, nil, func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "image/png")
			_, _ = w.Write(samplePNG)
		})
		res := &stubResolver{fn: func(ctx context.Context, host string) ([]netip.Addr, error) {
			return []netip.Addr{netip.MustParseAddr("93.184.216.34")}, nil
		}}
		f := &fetcher{resolver: res, dial: h.dial, timeout: 2 * time.Second}

		out, err := f.fetch(t.Context(), "http://cdn.example.com/icon.png?v=1")
		if err != nil {
			t.Fatalf("fetch failed: %v", err)
		}
		img := mustDecodePNG(t, out)
		if img.Bounds().Dx() != 64 || img.Bounds().Dy() != 64 {
			t.Fatalf("got %dx%d, want 64x64", img.Bounds().Dx(), img.Bounds().Dy())
		}
		if res.calls.Load() != 1 {
			t.Fatalf("expected 1 DNS lookup, got %d", res.calls.Load())
		}
		if dialed := h.dialedAddrs(); len(dialed) != 1 || dialed[0] != "93.184.216.34:80" {
			t.Fatalf("unexpected dialed addrs: %v", dialed)
		}
		reqs := h.recordedRequests()
		if len(reqs) != 1 {
			t.Fatalf("expected 1 request, got %d", len(reqs))
		}
		if reqs[0].host != "cdn.example.com" || reqs[0].uri != "/icon.png?v=1" {
			t.Fatalf("unexpected request target: %+v", reqs[0])
		}
		for _, forbidden := range []string{"Cookie", "Authorization", "Proxy-Authorization", "Referer", "Origin"} {
			if reqs[0].headers.Get(forbidden) != "" {
				t.Fatalf("request sent forbidden header %s=%q", forbidden, reqs[0].headers.Get(forbidden))
			}
		}
		if got := reqs[0].headers.Get("Accept-Encoding"); got != "identity" {
			t.Fatalf("expected Accept-Encoding=identity, got %q", got)
		}
	})

	t.Run("HTTPS IPv4 preserves hostname for TLS SNI and cert check", func(t *testing.T) {
		h := newMockHarness(t, []string{"cdn.example.com"}, nil, func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "image/png")
			_, _ = w.Write(samplePNG)
		})
		res := &stubResolver{fn: func(ctx context.Context, host string) ([]netip.Addr, error) {
			return []netip.Addr{netip.MustParseAddr("93.184.216.34")}, nil
		}}
		f := &fetcher{
			resolver:  res,
			dial:      h.dial,
			tlsConfig: &tls.Config{RootCAs: h.rootPool},
			timeout:   2 * time.Second,
		}

		out, err := f.fetch(t.Context(), "https://cdn.example.com/icon.png")
		if err != nil {
			t.Fatalf("HTTPS IPv4 fetch failed: %v", err)
		}
		_ = mustDecodePNG(t, out)
		if dialed := h.dialedAddrs(); len(dialed) != 1 || dialed[0] != "93.184.216.34:443" {
			t.Fatalf("unexpected dialed addrs: %v", dialed)
		}
		reqs := h.recordedRequests()
		if len(reqs) != 1 || reqs[0].serverName != "cdn.example.com" {
			t.Fatalf("expected SNI cdn.example.com, got %+v", reqs)
		}
	})

	t.Run("HTTPS IPv6 pins bracketed public IPv6 and preserves SNI", func(t *testing.T) {
		h := newMockHarness(t, []string{"cdn.example.com"}, nil, func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "image/png")
			_, _ = w.Write(samplePNG)
		})
		res := &stubResolver{fn: func(ctx context.Context, host string) ([]netip.Addr, error) {
			return []netip.Addr{netip.MustParseAddr("2606:4700:4700::1111")}, nil
		}}
		f := &fetcher{
			resolver:  res,
			dial:      h.dial,
			tlsConfig: &tls.Config{RootCAs: h.rootPool},
			timeout:   2 * time.Second,
		}

		out, err := f.fetch(t.Context(), "https://cdn.example.com/icon.png")
		if err != nil {
			t.Fatalf("HTTPS IPv6 fetch failed: %v", err)
		}
		_ = mustDecodePNG(t, out)
		if dialed := h.dialedAddrs(); len(dialed) != 1 || dialed[0] != "[2606:4700:4700::1111]:443" {
			t.Fatalf("unexpected dialed addrs: %v", dialed)
		}
		if reqs := h.recordedRequests(); len(reqs) != 1 || reqs[0].serverName != "cdn.example.com" {
			t.Fatalf("expected SNI cdn.example.com, got %+v", reqs)
		}
	})

	t.Run("direct public IPv4 and IPv6 literals skip DNS", func(t *testing.T) {
		h := newMockHarness(t, nil, []net.IP{net.ParseIP("93.184.216.34"), net.ParseIP("2606:4700:4700::1111")}, func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "image/png")
			_, _ = w.Write(samplePNG)
		})
		res := &stubResolver{fn: func(ctx context.Context, host string) ([]netip.Addr, error) {
			t.Fatalf("DNS should not be called for literal IP %q", host)
			return nil, nil
		}}
		f := &fetcher{
			resolver:  res,
			dial:      h.dial,
			tlsConfig: &tls.Config{RootCAs: h.rootPool},
			timeout:   2 * time.Second,
		}
		if _, err := f.fetch(t.Context(), "https://93.184.216.34/favicon.ico"); err != nil {
			t.Fatalf("literal IPv4 failed: %v", err)
		}
		if _, err := f.fetch(t.Context(), "https://[2606:4700:4700::1111]/favicon.ico"); err != nil {
			t.Fatalf("literal IPv6 failed: %v", err)
		}
		if res.calls.Load() != 0 {
			t.Fatalf("expected 0 DNS calls, got %d", res.calls.Load())
		}
	})

	t.Run("TLS certificate hostname mismatch rejected", func(t *testing.T) {
		h := newMockHarness(t, []string{"other.example.com"}, nil, func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "image/png")
			_, _ = w.Write(samplePNG)
		})
		res := &stubResolver{fn: func(ctx context.Context, host string) ([]netip.Addr, error) {
			return []netip.Addr{netip.MustParseAddr("93.184.216.34")}, nil
		}}
		f := &fetcher{
			resolver:  res,
			dial:      h.dial,
			tlsConfig: &tls.Config{RootCAs: h.rootPool},
			timeout:   2 * time.Second,
		}
		_, err := f.fetch(t.Context(), "https://cdn.example.com/secret/icon.png?token=ABC")
		if !errors.Is(err, errTLSFailed) {
			t.Fatalf("expected errTLSFailed, got %v", err)
		}
		if errors.Is(err, ErrBlocked) {
			t.Fatalf("TLS mismatch should be failure, not ErrBlocked: %v", err)
		}
		assertNoSensitiveLeak(t, err, "cdn.example.com", "other.example.com", "secret", "ABC")
	})
}

func TestFetchBlocksMixedAndPrivateDNSAndRebinding(t *testing.T) {
	samplePNG := makePNG(t, 32, 32, color.NRGBA{R: 1, G: 2, B: 3, A: 255})

	blockedCases := []struct {
		name  string
		addrs []netip.Addr
	}{
		{name: "private IPv4", addrs: []netip.Addr{netip.MustParseAddr("192.168.1.10")}},
		{name: "loopback IPv4", addrs: []netip.Addr{netip.MustParseAddr("127.0.0.1")}},
		{name: "link-local metadata", addrs: []netip.Addr{netip.MustParseAddr("169.254.169.254")}},
		{name: "CGNAT shared", addrs: []netip.Addr{netip.MustParseAddr("100.64.0.1")}},
		{name: "IPv6 loopback", addrs: []netip.Addr{netip.MustParseAddr("::1")}},
		{name: "IPv6 ULA", addrs: []netip.Addr{netip.MustParseAddr("fd00::1")}},
		{name: "IPv6 link-local", addrs: []netip.Addr{netip.MustParseAddr("fe80::1")}},
		{name: "IPv4-mapped loopback", addrs: []netip.Addr{netip.MustParseAddr("::ffff:127.0.0.1")}},
		{name: "mixed public and private IPv4", addrs: []netip.Addr{netip.MustParseAddr("93.184.216.34"), netip.MustParseAddr("10.0.0.5")}},
		{name: "mixed public IPv6 and link-local", addrs: []netip.Addr{netip.MustParseAddr("2606:4700:4700::1111"), netip.MustParseAddr("fe80::1")}},
		{name: "mixed public IPv4 and 4-in-6 loopback", addrs: []netip.Addr{netip.MustParseAddr("93.184.216.34"), netip.MustParseAddr("::ffff:127.0.0.1")}},
	}

	for _, tc := range blockedCases {
		t.Run(tc.name, func(t *testing.T) {
			dialed := false
			f := &fetcher{
				resolver: &stubResolver{fn: func(ctx context.Context, host string) ([]netip.Addr, error) {
					return tc.addrs, nil
				}},
				dial: func(ctx context.Context, network, addr string) (net.Conn, error) {
					dialed = true
					return nil, errors.New("must not dial")
				},
				timeout: time.Second,
			}
			_, err := f.fetch(t.Context(), "https://cdn.example.com/private/icon.png?key=SECRET")
			if !errors.Is(err, ErrBlocked) {
				t.Fatalf("expected ErrBlocked, got %v", err)
			}
			if dialed {
				t.Fatal("dial was invoked for blocked address")
			}
			assertNoSensitiveLeak(t, err, "cdn.example.com", "private", "SECRET", "127.0.0.1", "10.0.0.5")
		})
	}

	t.Run("DNS rebinding mid-fetch and across fetches", func(t *testing.T) {
		h := newMockHarness(t, []string{"rebind.example.com"}, nil, func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "image/png")
			_, _ = w.Write(samplePNG)
		})
		res := &stubResolver{fn: func(ctx context.Context, host string) ([]netip.Addr, error) {
			// Call 1 returns public IP; call 2 flips to loopback (simulated DNS rebinding).
			if host != "rebind.example.com" {
				t.Fatalf("unexpected host %q", host)
			}
			return []netip.Addr{netip.MustParseAddr("93.184.216.34")}, nil
		}}
		var callNum atomic.Int32
		res.fn = func(ctx context.Context, host string) ([]netip.Addr, error) {
			if callNum.Add(1) == 1 {
				return []netip.Addr{netip.MustParseAddr("93.184.216.34")}, nil
			}
			return []netip.Addr{netip.MustParseAddr("127.0.0.1")}, nil
		}

		f := &fetcher{
			resolver:  res,
			dial:      h.dial,
			tlsConfig: &tls.Config{RootCAs: h.rootPool},
			timeout:   2 * time.Second,
		}

		// First fetch resolves once and dials ONLY the verified public IP.
		if _, err := f.fetch(t.Context(), "https://rebind.example.com/favicon.ico"); err != nil {
			t.Fatalf("first fetch failed: %v", err)
		}
		if res.calls.Load() != 1 {
			t.Fatalf("expected 1 lookup during first fetch, got %d", res.calls.Load())
		}
		if dialed := h.dialedAddrs(); len(dialed) != 1 || dialed[0] != "93.184.216.34:443" {
			t.Fatalf("unexpected dialed addrs after first fetch: %v", dialed)
		}

		// Second fetch observes changed DNS -> blocked, ZERO additional dials.
		_, err := f.fetch(t.Context(), "https://rebind.example.com/favicon.ico")
		if !errors.Is(err, ErrBlocked) {
			t.Fatalf("expected ErrBlocked on rebound DNS, got %v", err)
		}
		if dialed := h.dialedAddrs(); len(dialed) != 1 {
			t.Fatalf("rebound fetch must not dial again, got %v", dialed)
		}
	})
}

func TestFetchRedirectsAuthStatusCompressionAndLimits(t *testing.T) {
	samplePNG := makePNG(t, 32, 32, color.NRGBA{R: 10, G: 20, B: 30, A: 255})
	pubResolver := &stubResolver{fn: func(ctx context.Context, host string) ([]netip.Addr, error) {
		return []netip.Addr{netip.MustParseAddr("93.184.216.34")}, nil
	}}

	t.Run("all 3xx redirects blocked without following or leaking Location", func(t *testing.T) {
		for _, code := range []int{301, 302, 303, 307, 308} {
			h := newMockHarness(t, []string{"cdn.example.com"}, nil, func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Location", "http://127.0.0.1/internal?leak=REDIRECT_SECRET")
				w.WriteHeader(code)
			})
			f := &fetcher{resolver: pubResolver, dial: h.dial, timeout: time.Second}
			_, err := f.fetch(t.Context(), "http://cdn.example.com/icon.png?src=ORIG_SECRET")
			if !errors.Is(err, ErrBlocked) {
				t.Fatalf("status %d: expected ErrBlocked, got %v", code, err)
			}
			if len(h.dialedAddrs()) != 1 || len(h.recordedRequests()) != 1 {
				t.Fatalf("status %d: redirect was followed! dials=%v", code, h.dialedAddrs())
			}
			assertNoSensitiveLeak(t, err, "REDIRECT_SECRET", "ORIG_SECRET", "127.0.0.1", "cdn.example.com")
		}
	})

	t.Run("auth challenges fail without ErrBlocked or leaking realm", func(t *testing.T) {
		for _, tc := range []struct {
			name   string
			status int
			hdr    string
			val    string
		}{
			{"401 basic", http.StatusUnauthorized, "WWW-Authenticate", `Basic realm="SecretPanel"`},
			{"407 proxy", http.StatusProxyAuthRequired, "Proxy-Authenticate", `Basic realm="CorpProxy"`},
			{"200 with WWW-Authenticate", http.StatusOK, "WWW-Authenticate", `Bearer realm="LeakMe"`},
		} {
			h := newMockHarness(t, []string{"cdn.example.com"}, nil, func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set(tc.hdr, tc.val)
				w.Header().Set("Content-Type", "image/png")
				w.WriteHeader(tc.status)
				if tc.status == http.StatusOK {
					_, _ = w.Write(samplePNG)
				}
			})
			f := &fetcher{resolver: pubResolver, dial: h.dial, timeout: time.Second}
			_, err := f.fetch(t.Context(), "http://cdn.example.com/icon.png?token=AUTH_SECRET")
			if err == nil {
				t.Fatalf("%s: expected error", tc.name)
			}
			if errors.Is(err, ErrBlocked) {
				t.Fatalf("%s: auth challenge should fail, not ErrBlocked: %v", tc.name, err)
			}
			assertNoSensitiveLeak(t, err, "SecretPanel", "CorpProxy", "LeakMe", "AUTH_SECRET", "cdn.example.com")
		}
	})

	t.Run("non-200 HTTP statuses fail without ErrBlocked", func(t *testing.T) {
		for _, code := range []int{204, 403, 404, 500, 502} {
			h := newMockHarness(t, []string{"cdn.example.com"}, nil, func(w http.ResponseWriter, r *http.Request) {
				w.WriteHeader(code)
			})
			f := &fetcher{resolver: pubResolver, dial: h.dial, timeout: time.Second}
			_, err := f.fetch(t.Context(), "http://cdn.example.com/icon.png")
			if err == nil || errors.Is(err, ErrBlocked) {
				t.Fatalf("status %d: expected non-blocked error, got %v", code, err)
			}
		}
	})

	t.Run("compression bypass rejected", func(t *testing.T) {
		var gz bytes.Buffer
		zw := gzip.NewWriter(&gz)
		_, _ = zw.Write(samplePNG)
		_ = zw.Close()

		for _, enc := range []string{"gzip", "deflate", "br", "zstd", "identity, gzip"} {
			h := newMockHarness(t, []string{"cdn.example.com"}, nil, func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "image/png")
				w.Header().Set("Content-Encoding", enc)
				_, _ = w.Write(gz.Bytes())
			})
			f := &fetcher{resolver: pubResolver, dial: h.dial, timeout: time.Second}
			_, err := f.fetch(t.Context(), "http://cdn.example.com/icon.png")
			if err == nil || errors.Is(err, ErrBlocked) {
				t.Fatalf("Content-Encoding %q: expected non-blocked error, got %v", enc, err)
			}
		}
	})

	t.Run("HTML, SVG, executable, and spoofed content rejected", func(t *testing.T) {
		cases := []struct {
			name string
			ct   string
			body []byte
		}{
			{"HTML", "text/html; charset=utf-8", []byte("<html><body>login</body></html>")},
			{"SVG", "image/svg+xml", []byte(`<svg xmlns="http://www.w3.org/2000/svg"></svg>`)},
			{"octet-stream PNG", "application/octet-stream", samplePNG},
			{"empty content-type", "", samplePNG},
			{"spoofed image/png with HTML", "image/png", []byte("<html>not png</html>")},
			{"spoofed image/png with EXE", "image/png", []byte("MZ\x90\x00not png")},
		}
		for _, tc := range cases {
			h := newMockHarness(t, []string{"cdn.example.com"}, nil, func(w http.ResponseWriter, r *http.Request) {
				if tc.ct != "" {
					w.Header().Set("Content-Type", tc.ct)
				}
				_, _ = w.Write(tc.body)
			})
			f := &fetcher{resolver: pubResolver, dial: h.dial, timeout: time.Second}
			_, err := f.fetch(t.Context(), "http://cdn.example.com/icon.png")
			if err == nil || errors.Is(err, ErrBlocked) {
				t.Fatalf("%s: expected non-blocked error, got %v", tc.name, err)
			}
		}
	})

	t.Run("response size limits enforced on Content-Length and streamed body", func(t *testing.T) {
		// Content-Length > 512 KiB rejected before reading full body.
		hHeader := newMockHarness(t, []string{"cdn.example.com"}, nil, func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "image/png")
			w.Header().Set("Content-Length", "524289")
			w.WriteHeader(http.StatusOK)
		})
		fHeader := &fetcher{resolver: pubResolver, dial: hHeader.dial, timeout: time.Second}
		if _, err := fHeader.fetch(t.Context(), "http://cdn.example.com/icon.png"); err == nil || errors.Is(err, ErrBlocked) {
			t.Fatalf("expected non-blocked size error for large Content-Length, got %v", err)
		}

		// Chunked stream > 512 KiB stopped at limit+1 and rejected.
		var written atomic.Int64
		hStream := newMockHarness(t, []string{"cdn.example.com"}, nil, func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "image/png")
			chunk := bytes.Repeat([]byte("A"), 32<<10)
			for range 64 {
				n, err := w.Write(chunk)
				written.Add(int64(n))
				if err != nil {
					return
				}
			}
		})
		fStream := &fetcher{resolver: pubResolver, dial: hStream.dial, timeout: 2 * time.Second}
		if _, err := fStream.fetch(t.Context(), "http://cdn.example.com/icon.png"); err == nil || errors.Is(err, ErrBlocked) {
			t.Fatalf("expected non-blocked size error for oversized stream, got %v", err)
		}
		if written.Load() >= 1<<20 {
			t.Fatalf("client read too much oversized body: %d bytes", written.Load())
		}
	})
}

func TestFetchTimeouts(t *testing.T) {
	pubResolver := &stubResolver{fn: func(ctx context.Context, host string) ([]netip.Addr, error) {
		return []netip.Addr{netip.MustParseAddr("93.184.216.34")}, nil
	}}

	assertTimeout := func(t *testing.T, err error, forbidden ...string) {
		t.Helper()
		if err == nil || errors.Is(err, ErrBlocked) {
			t.Fatalf("expected non-blocked timeout error, got %v", err)
		}
		if !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("expected errors.Is(err, context.DeadlineExceeded), got %v", err)
		}
		var netErr net.Error
		if !errors.As(err, &netErr) || !netErr.Timeout() {
			t.Fatalf("expected net.Error.Timeout() == true, got %v", err)
		}
		if err.Error() != "获取图标超时" {
			t.Fatalf("expected sanitized Chinese timeout message, got %q", err.Error())
		}
		assertNoSensitiveLeak(t, err, forbidden...)
	}

	t.Run("slow DNS times out", func(t *testing.T) {
		f := &fetcher{
			resolver: &stubResolver{fn: func(ctx context.Context, host string) ([]netip.Addr, error) {
				<-ctx.Done()
				return nil, ctx.Err()
			}},
			timeout: 80 * time.Millisecond,
		}
		_, err := f.fetch(t.Context(), "https://slow.example.com/icon.png?token=DNS_SECRET")
		assertTimeout(t, err, "slow.example.com", "DNS_SECRET")
	})

	t.Run("slow dial times out", func(t *testing.T) {
		f := &fetcher{
			resolver: pubResolver,
			dial: func(ctx context.Context, network, addr string) (net.Conn, error) {
				<-ctx.Done()
				return nil, ctx.Err()
			},
			timeout: 80 * time.Millisecond,
		}
		_, err := f.fetch(t.Context(), "http://slow.example.com/icon.png?token=DIAL_SECRET")
		assertTimeout(t, err, "slow.example.com", "DIAL_SECRET", "93.184.216.34")
	})

	t.Run("slow response body times out", func(t *testing.T) {
		h := newMockHarness(t, []string{"slow.example.com"}, nil, func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "image/png")
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write(pngSignature)
			time.Sleep(500 * time.Millisecond)
		})
		f := &fetcher{resolver: pubResolver, dial: h.dial, timeout: 100 * time.Millisecond}
		_, err := f.fetch(t.Context(), "http://slow.example.com/icon.png?token=BODY_SECRET")
		assertTimeout(t, err, "slow.example.com", "BODY_SECRET")
	})

	t.Run("caller cancellation preserves context.Canceled with sanitized message", func(t *testing.T) {
		ctx, cancel := context.WithCancel(t.Context())
		cancel()
		f := &fetcher{
			resolver: &stubResolver{fn: func(ctx context.Context, host string) ([]netip.Addr, error) {
				return nil, ctx.Err()
			}},
			timeout: time.Second,
		}
		_, err := f.fetch(ctx, "https://cancel.example.com/icon.png?token=CANCEL_SECRET")
		if err == nil || errors.Is(err, ErrBlocked) {
			t.Fatalf("expected non-blocked cancel error, got %v", err)
		}
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("expected errors.Is(err, context.Canceled), got %v", err)
		}
		if err.Error() != "获取图标已取消" {
			t.Fatalf("expected sanitized Chinese cancel message, got %q", err.Error())
		}
		assertNoSensitiveLeak(t, err, "cancel.example.com", "CANCEL_SECRET")
	})
}

func TestLogsAndErrorsNeverLeakURLsOrCredentials(t *testing.T) {
	var logBuf bytes.Buffer
	origOut := log.Writer()
	log.SetOutput(&logBuf)
	defer log.SetOutput(origOut)

	secrets := []string{
		"alice",
		"s3cr3tpass",
		"secret-path",
		"API_KEY_999",
		"cdn.example.com",
		"redirect-target.example.net",
		"LEAK_LOC",
		"PrivateRealm",
	}

	// 1. Candidate rejections with credentials & private targets.
	for _, pair := range [][2]string{
		{"https://alice:s3cr3tpass@cdn.example.com/secret-path?key=API_KEY_999", ""},
		{"https://cdn.example.com/", "https://alice:s3cr3tpass@cdn.example.com/secret-path?key=API_KEY_999"},
		{"http://127.0.0.1:8080/secret-path?key=API_KEY_999", ""},
	} {
		_, err := Candidate(pair[0], pair[1])
		if err == nil {
			t.Fatalf("expected error for %v", pair)
		}
		assertNoSensitiveLeak(t, err, secrets...)
	}

	// Direct Fetch rejects control characters before DNS/dial.
	{
		f := &fetcher{
			resolver: &stubResolver{fn: func(ctx context.Context, host string) ([]netip.Addr, error) {
				t.Fatal("DNS must not run for control-character URL")
				return nil, nil
			}},
			timeout: time.Second,
		}
		_, err := f.fetch(t.Context(), "https://cdn.example.com/secret-path?key=API_KEY_999\r\n")
		if !errors.Is(err, ErrBlocked) {
			t.Fatalf("expected ErrBlocked for control-character Fetch input, got %v", err)
		}
		assertNoSensitiveLeak(t, err, secrets...)
	}

	// 2. Fetch errors across DNS error, mixed DNS, redirect, auth, network error, corrupt image.
	pubResolver := &stubResolver{fn: func(ctx context.Context, host string) ([]netip.Addr, error) {
		return []netip.Addr{netip.MustParseAddr("93.184.216.34")}, nil
	}}
	sensitiveURL := "http://cdn.example.com/secret-path/icon.png?key=API_KEY_999"

	checkFetchErr := func(name string, f *fetcher) {
		t.Helper()
		_, err := f.fetch(t.Context(), sensitiveURL)
		if err == nil {
			t.Fatalf("%s: expected error", name)
		}
		assertNoSensitiveLeak(t, err, secrets...)
	}

	checkFetchErr("dns error", &fetcher{
		resolver: &stubResolver{fn: func(ctx context.Context, host string) ([]netip.Addr, error) {
			return nil, &net.DNSError{Err: "no such host", Name: host}
		}},
		timeout: time.Second,
	})
	checkFetchErr("mixed dns", &fetcher{
		resolver: &stubResolver{fn: func(ctx context.Context, host string) ([]netip.Addr, error) {
			return []netip.Addr{netip.MustParseAddr("93.184.216.34"), netip.MustParseAddr("10.0.0.1")}, nil
		}},
		timeout: time.Second,
	})
	checkFetchErr("dial error", &fetcher{
		resolver: pubResolver,
		dial: func(ctx context.Context, network, addr string) (net.Conn, error) {
			return nil, &net.OpError{Op: "dial", Net: "tcp", Err: io.ErrUnexpectedEOF}
		},
		timeout: time.Second,
	})

	hRedirect := newMockHarness(t, []string{"cdn.example.com"}, nil, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Location", "https://redirect-target.example.net/steal?token=LEAK_LOC")
		w.WriteHeader(http.StatusFound)
	})
	checkFetchErr("redirect", &fetcher{resolver: pubResolver, dial: hRedirect.dial, timeout: time.Second})

	hAuth := newMockHarness(t, []string{"cdn.example.com"}, nil, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("WWW-Authenticate", `Basic realm="PrivateRealm"`)
		w.WriteHeader(http.StatusUnauthorized)
	})
	checkFetchErr("auth", &fetcher{resolver: pubResolver, dial: hAuth.dial, timeout: time.Second})

	hCorrupt := newMockHarness(t, []string{"cdn.example.com"}, nil, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "image/png")
		_, _ = w.Write([]byte("corrupt-data-with-API_KEY_999"))
	})
	checkFetchErr("corrupt", &fetcher{resolver: pubResolver, dial: hCorrupt.dial, timeout: time.Second})

	// 3. Global log output must remain empty (zero leaked URLs/credentials/headers/payloads).
	if got := strings.TrimSpace(logBuf.String()); got != "" {
		t.Fatalf("siteicon wrote unexpected log output: %q", got)
	}
}
