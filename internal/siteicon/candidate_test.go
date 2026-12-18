package siteicon

import (
	"errors"
	"strings"
	"testing"
)

func TestCandidate(t *testing.T) {
	tests := []struct {
		name        string
		bookmarkURL string
		iconURL     string
		want        string
		wantBlocked bool
	}{
		// Public CDN and saved icon URLs.
		{
			name:        "public CDN icon preserves path and query, strips fragment",
			bookmarkURL: "https://app.example.com/dashboard?session=secret#top",
			iconURL:     "HTTPS://CDN.Example.NET:443/assets/icon.png?v=2&size=64#frag",
			want:        "https://cdn.example.net/assets/icon.png?v=2&size=64",
		},
		{
			name:        "icon URL without path gets default root slash",
			bookmarkURL: "https://example.com/page",
			iconURL:     "https://cdn.example.com",
			want:        "https://cdn.example.com/",
		},
		{
			name:        "icon URL without path but with query gets default root slash",
			bookmarkURL: "https://example.com/page",
			iconURL:     "http://cdn.example.com:80?v=1#hash",
			want:        "http://cdn.example.com/?v=1",
		},
		{
			name:        "icon URL trailing FQDN dot normalized",
			bookmarkURL: "https://example.com/",
			iconURL:     "https://cdn.example.com./img/fav.ico",
			want:        "https://cdn.example.com/img/fav.ico",
		},

		// Fallback to bookmark root /favicon.ico when iconURL is empty.
		{
			name:        "empty icon URL uses bookmark root favicon and strips path query fragment",
			bookmarkURL: "HTTPS://Example.COM:443/a/b/c?token=secret123#section",
			iconURL:     "",
			want:        "https://example.com/favicon.ico",
		},
		{
			name:        "space-only icon URL treated as empty",
			bookmarkURL: "http://example.com:80/docs?k=v#x",
			iconURL:     "   ",
			want:        "http://example.com/favicon.ico",
		},
		{
			name:        "punycode and test domains allowed",
			bookmarkURL: "https://xn--bcher-kva.example/page",
			iconURL:     "",
			want:        "https://xn--bcher-kva.example/favicon.ico",
		},
		{
			name:        "repo test TLD allowed",
			bookmarkURL: "https://example.test/path",
			iconURL:     "",
			want:        "https://example.test/favicon.ico",
		},
		{
			name:        "public IPv4 literal allowed",
			bookmarkURL: "http://93.184.216.34:80/page?q=1",
			iconURL:     "",
			want:        "http://93.184.216.34/favicon.ico",
		},
		{
			name:        "public IPv6 literal allowed",
			bookmarkURL: "https://[2606:4700:4700::1111]:443/page",
			iconURL:     "",
			want:        "https://[2606:4700:4700::1111]/favicon.ico",
		},
		{
			name:        "IPv4-mapped public IPv6 normalized to IPv4",
			bookmarkURL: "http://[::ffff:93.184.216.34]/page",
			iconURL:     "",
			want:        "http://93.184.216.34/favicon.ico",
		},

		// Saved invalid icon URL must NOT fall back to bookmark URL.
		{
			name:        "invalid icon URL with credentials does not fall back to bookmark",
			bookmarkURL: "https://example.com/page",
			iconURL:     "https://alice:s3cr3t@cdn.example.com/icon.png",
			wantBlocked: true,
		},
		{
			name:        "private icon URL does not fall back to public bookmark",
			bookmarkURL: "https://example.com/page",
			iconURL:     "http://127.0.0.1/icon.png",
			wantBlocked: true,
		},
		{
			name:        "data URL icon rejected without falling back",
			bookmarkURL: "https://example.com/page",
			iconURL:     "data:image/png;base64,iVBORw0KGgo=",
			wantBlocked: true,
		},
		{
			name:        "relative icon URL rejected without falling back",
			bookmarkURL: "https://example.com/page",
			iconURL:     "/favicon.png",
			wantBlocked: true,
		},

		// Credentials rejected.
		{
			name:        "bookmark with user and pass rejected",
			bookmarkURL: "https://user:pass@example.com/page",
			iconURL:     "",
			wantBlocked: true,
		},
		{
			name:        "bookmark with user only rejected",
			bookmarkURL: "https://user@example.com/page",
			iconURL:     "",
			wantBlocked: true,
		},
		{
			name:        "bookmark with empty userinfo rejected",
			bookmarkURL: "https://@example.com/page",
			iconURL:     "",
			wantBlocked: true,
		},
		{
			name:        "backslash credential trick rejected",
			bookmarkURL: `http://evil.example.com\@127.0.0.1/page`,
			iconURL:     "",
			wantBlocked: true,
		},

		// Schemes and ports.
		{
			name:        "ftp scheme rejected",
			bookmarkURL: "ftp://example.com/file",
			iconURL:     "",
			wantBlocked: true,
		},
		{
			name:        "javascript scheme rejected",
			bookmarkURL: "https://example.com/",
			iconURL:     "javascript:alert(1)",
			wantBlocked: true,
		},
		{
			name:        "opaque URL rejected",
			bookmarkURL: "http:example.com/favicon.ico",
			iconURL:     "",
			wantBlocked: true,
		},
		{
			name:        "http non-standard port 8080 rejected",
			bookmarkURL: "http://example.com:8080/page",
			iconURL:     "",
			wantBlocked: true,
		},
		{
			name:        "https non-standard port 8443 rejected",
			bookmarkURL: "https://example.com:8443/page",
			iconURL:     "",
			wantBlocked: true,
		},
		{
			name:        "http on port 443 rejected",
			bookmarkURL: "http://example.com:443/page",
			iconURL:     "",
			wantBlocked: true,
		},
		{
			name:        "https on port 80 rejected",
			bookmarkURL: "https://example.com:80/page",
			iconURL:     "",
			wantBlocked: true,
		},
		{
			name:        "leading zero port rejected",
			bookmarkURL: "http://example.com:080/page",
			iconURL:     "",
			wantBlocked: true,
		},
		{
			name:        "empty port colon rejected",
			bookmarkURL: "https://example.com:/page",
			iconURL:     "",
			wantBlocked: true,
		},

		// Local and single-label hostnames.
		{
			name:        "localhost rejected",
			bookmarkURL: "http://localhost/admin",
			wantBlocked: true,
		},
		{
			name:        "localhost with trailing dot rejected",
			bookmarkURL: "http://localhost./admin",
			wantBlocked: true,
		},
		{
			name:        "subdomain of localhost rejected",
			bookmarkURL: "http://panel.localhost/admin",
			wantBlocked: true,
		},
		{
			name:        "mDNS .local rejected",
			bookmarkURL: "http://nas.local/",
			wantBlocked: true,
		},
		{
			name:        "cloud metadata .internal rejected",
			bookmarkURL: "http://metadata.google.internal/",
			wantBlocked: true,
		},
		{
			name:        "RFC 8375 .home.arpa rejected",
			bookmarkURL: "http://router.home.arpa/",
			wantBlocked: true,
		},
		{
			name:        "reverse DNS .arpa rejected",
			bookmarkURL: "http://1.0.0.127.in-addr.arpa/",
			wantBlocked: true,
		},
		{
			name:        "single-label intranet host rejected",
			bookmarkURL: "http://intranet/dashboard",
			wantBlocked: true,
		},
		{
			name:        "localdomain rejected",
			bookmarkURL: "http://box.localdomain/",
			wantBlocked: true,
		},
		{
			name:        "private .lan rejected",
			bookmarkURL: "http://pve.lan/",
			wantBlocked: true,
		},
		{
			name:        "non-ASCII homograph dot rejected",
			bookmarkURL: "http://nas。local/",
			wantBlocked: true,
		},

		// Non-public IPv4 literals.
		{name: "0.0.0.0 rejected", bookmarkURL: "http://0.0.0.0/", wantBlocked: true},
		{name: "10.0.0.1 rejected", bookmarkURL: "http://10.0.0.1/", wantBlocked: true},
		{name: "100.64.0.1 CGNAT rejected", bookmarkURL: "http://100.64.0.1/", wantBlocked: true},
		{name: "127.0.0.1 loopback rejected", bookmarkURL: "http://127.0.0.1/", wantBlocked: true},
		{name: "169.254.169.254 link-local rejected", bookmarkURL: "http://169.254.169.254/latest/meta-data/", wantBlocked: true},
		{name: "172.16.0.1 private rejected", bookmarkURL: "http://172.16.0.1/", wantBlocked: true},
		{name: "192.0.0.1 protocol rejected", bookmarkURL: "http://192.0.0.1/", wantBlocked: true},
		{name: "192.0.2.1 doc rejected", bookmarkURL: "http://192.0.2.1/", wantBlocked: true},
		{name: "192.88.99.1 6to4 relay rejected", bookmarkURL: "http://192.88.99.1/", wantBlocked: true},
		{name: "192.168.1.1 private rejected", bookmarkURL: "http://192.168.1.1/", wantBlocked: true},
		{name: "198.18.0.1 benchmark rejected", bookmarkURL: "http://198.18.0.1/", wantBlocked: true},
		{name: "198.51.100.1 doc rejected", bookmarkURL: "http://198.51.100.1/", wantBlocked: true},
		{name: "203.0.113.1 doc rejected", bookmarkURL: "http://203.0.113.1/", wantBlocked: true},
		{name: "224.0.0.1 multicast rejected", bookmarkURL: "http://224.0.0.1/", wantBlocked: true},
		{name: "240.0.0.1 reserved rejected", bookmarkURL: "http://240.0.0.1/", wantBlocked: true},
		{name: "255.255.255.255 broadcast rejected", bookmarkURL: "http://255.255.255.255/", wantBlocked: true},

		// Non-standard numeric IP encodings.
		{name: "octal IP rejected", bookmarkURL: "http://0177.0.0.1/", wantBlocked: true},
		{name: "short IPv4 rejected", bookmarkURL: "http://127.1/", wantBlocked: true},
		{name: "decimal IP rejected", bookmarkURL: "http://2130706433/", wantBlocked: true},
		{name: "hex IP rejected", bookmarkURL: "http://0x7f.0.0.1/", wantBlocked: true},

		// Non-public IPv6 literals.
		{name: "IPv6 unspecified rejected", bookmarkURL: "http://[::]/", wantBlocked: true},
		{name: "IPv6 loopback rejected", bookmarkURL: "http://[::1]/", wantBlocked: true},
		{name: "IPv4-mapped loopback rejected", bookmarkURL: "http://[::ffff:127.0.0.1]/", wantBlocked: true},
		{name: "IPv4-mapped hex loopback rejected", bookmarkURL: "http://[::ffff:7f00:1]/", wantBlocked: true},
		{name: "IPv4-mapped private rejected", bookmarkURL: "http://[::ffff:10.0.0.1]/", wantBlocked: true},
		{name: "NAT64 rejected", bookmarkURL: "http://[64:ff9b::93.184.216.34]/", wantBlocked: true},
		{name: "IPv6 ULA rejected", bookmarkURL: "http://[fc00::1]/", wantBlocked: true},
		{name: "IPv6 link-local rejected", bookmarkURL: "http://[fe80::1]/", wantBlocked: true},
		{name: "IPv6 zone ID rejected", bookmarkURL: "http://[fe80::1%25eth0]/", wantBlocked: true},
		{name: "IPv6 multicast rejected", bookmarkURL: "http://[ff02::1]/", wantBlocked: true},
		{name: "IPv6 Teredo rejected", bookmarkURL: "http://[2001::1]/", wantBlocked: true},
		{name: "IPv6 doc rejected", bookmarkURL: "http://[2001:db8::1]/", wantBlocked: true},
		{name: "IPv6 6to4 rejected", bookmarkURL: "http://[2002:7f00:1::1]/", wantBlocked: true},
		{name: "IPv6 RFC9637 doc rejected", bookmarkURL: "http://[3fff::1]/", wantBlocked: true},

		// Malformed / control / empty / overlong.
		{name: "both empty rejected", bookmarkURL: "", iconURL: "", wantBlocked: true},
		{name: "control character rejected", bookmarkURL: "https://example.com/\r\n", wantBlocked: true},
		{name: "leading newline rejected", bookmarkURL: "\nhttps://example.com/", wantBlocked: true},
		{name: "tab in icon URL rejected", bookmarkURL: "https://example.com/", iconURL: "\t", wantBlocked: true},
		{name: "overlong URL rejected", bookmarkURL: "https://example.com/" + strings.Repeat("a", maxURLLength), wantBlocked: true},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got, err := Candidate(tc.bookmarkURL, tc.iconURL)
			if tc.wantBlocked {
				if err == nil {
					t.Fatalf("expected ErrBlocked, got candidate %q", got)
				}
				if !errors.Is(err, ErrBlocked) {
					t.Fatalf("expected errors.Is(err, ErrBlocked), got %v", err)
				}
				assertNoSensitiveLeak(t, err, tc.bookmarkURL, tc.iconURL, "alice", "s3cr3t", "user", "pass", "example.com", "127.0.0.1")
				return
			}
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if got != tc.want {
				t.Fatalf("got %q, want %q", got, tc.want)
			}
		})
	}
}

func TestCandidateGroupingEquivalence(t *testing.T) {
	pairs := [][4]string{
		{
			"https://example.com/page1?a=1#one", "",
			"HTTPS://EXAMPLE.COM.:443/page2?b=2#two", "",
		},
		{
			"https://a.example.com/", "HTTPS://CDN.Example.COM:443/icon.png?v=1#a",
			"https://b.example.com/", "https://cdn.example.com/icon.png?v=1#b",
		},
		{
			"http://example.com/", "http://cdn.example.com:80",
			"http://example.com/", "http://cdn.example.com/",
		},
		{
			"http://[::ffff:93.184.216.34]/a", "",
			"http://93.184.216.34:80/b", "",
		},
	}
	for i, p := range pairs {
		c1, err1 := Candidate(p[0], p[1])
		c2, err2 := Candidate(p[2], p[3])
		if err1 != nil || err2 != nil {
			t.Fatalf("pair %d unexpected error: %v, %v", i, err1, err2)
		}
		if c1 != c2 {
			t.Fatalf("pair %d mismatch: %q != %q", i, c1, c2)
		}
	}
}

func assertNoSensitiveLeak(t *testing.T, err error, forbidden ...string) {
	t.Helper()
	if err == nil {
		return
	}
	msg := err.Error()
	for _, token := range forbidden {
		if len(token) < 3 {
			continue
		}
		if strings.Contains(strings.ToLower(msg), strings.ToLower(token)) {
			t.Fatalf("error message %q leaked sensitive value %q", msg, token)
		}
	}
}
