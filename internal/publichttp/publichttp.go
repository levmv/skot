// Package publichttp guards outbound requests to untrusted public URLs.
package publichttp

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"strings"
	"time"
)

// ErrURLNotAllowed identifies a URL rejected by the public-web destination policy.
var ErrURLNotAllowed = errors.New("web destination not allowed")

const nonPublicDestinationMessage = "private, local, and special-purpose destinations are not allowed"

func urlPolicyError(message string) error { return fmt.Errorf("%w: %s", ErrURLNotAllowed, message) }

// Policy selects the URL schemes permitted for the initial URL and all redirects.
type Policy int

const (
	HTTPOrHTTPS Policy = iota
	HTTPSOnly
)

// NewClient returns a direct, credential-free client. Do not use an environment
// proxy or an application-owned transport: the dialer must make the connection
// to the very address it checked. Call ParseURL on the initial URL before Do.
func (policy Policy) NewClient() *http.Client {
	return &http.Client{
		Transport: &http.Transport{
			DialContext:            dialPublic,
			ForceAttemptHTTP2:      true,
			TLSHandshakeTimeout:    10 * time.Second,
			ExpectContinueTimeout:  time.Second,
			IdleConnTimeout:        90 * time.Second,
			MaxIdleConns:           100,
			MaxResponseHeaderBytes: 64 << 10,
		},
		CheckRedirect: func(request *http.Request, via []*http.Request) error {
			if len(via) >= 5 {
				return errors.New("too many redirects")
			}
			// A URL's query can carry a signature. Do not disclose it in Referer.
			request.Header.Del("Referer")
			_, err := policy.ParseURL(request.URL.String())
			return err
		},
	}
}

func dialPublic(ctx context.Context, network, address string) (net.Conn, error) {
	host, port, err := net.SplitHostPort(address)
	if err != nil {
		return nil, err
	}
	addresses, err := net.DefaultResolver.LookupIP(ctx, "ip", host)
	if err != nil {
		return nil, err
	}
	for _, ip := range addresses {
		if !isPublicIP(ip) {
			return nil, urlPolicyError(fmt.Sprintf("destination %s resolves to a non-public address", host))
		}
	}
	if len(addresses) == 0 {
		return nil, fmt.Errorf("destination %s has no address", host)
	}
	dialer := net.Dialer{Timeout: 15 * time.Second, KeepAlive: 30 * time.Second}
	var lastErr error
	for _, ip := range addresses {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		conn, err := dialer.DialContext(ctx, network, net.JoinHostPort(ip.String(), port))
		if err == nil {
			return conn, nil
		}
		lastErr = err
	}
	return nil, lastErr
}

// ParseURL checks a URL without performing network I/O. DNS answers are checked at dial time.
func (policy Policy) ParseURL(raw string) (*url.URL, error) {
	target, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || target.Hostname() == "" {
		return nil, urlPolicyError("URL must be absolute")
	}
	if policy == HTTPSOnly && target.Scheme != "https" {
		return nil, urlPolicyError("URL scheme must be https")
	}
	if target.Scheme != "http" && target.Scheme != "https" {
		return nil, urlPolicyError("URL scheme must be http or https")
	}
	if target.User != nil {
		return nil, urlPolicyError("URL credentials are not allowed")
	}
	hostname := strings.TrimRight(strings.ToLower(target.Hostname()), ".")
	if hostname == "" || hostname == "localhost" || strings.HasSuffix(hostname, ".localhost") {
		return nil, urlPolicyError(nonPublicDestinationMessage)
	}
	if address, err := netip.ParseAddr(hostname); err == nil && !isPublicAddr(address) {
		return nil, urlPolicyError(nonPublicDestinationMessage)
	}
	return target, nil
}

func isPublicIP(address net.IP) bool {
	parsed, ok := netip.AddrFromSlice(address)
	return ok && isPublicAddr(parsed)
}

func isPublicAddr(address netip.Addr) bool {
	if !address.IsValid() || address.Zone() != "" {
		return false
	}
	address = address.Unmap()
	if !address.IsGlobalUnicast() {
		return false
	}
	for _, prefix := range nonPublicPrefixes {
		if prefix.Contains(address) {
			return false
		}
	}
	if wellKnownNAT64Prefix.Contains(address) {
		bytes := address.As16()
		translated := netip.AddrFrom4([4]byte{bytes[12], bytes[13], bytes[14], bytes[15]})
		return isPublicAddr(translated)
	}
	return true
}

var wellKnownNAT64Prefix = netip.MustParsePrefix("64:ff9b::/96")

// Conservatively reject IANA special-purpose ranges which are wholly or
// predominantly not globally reachable. IsPrivate alone only covers RFC 1918
// and IPv6 ULA, leaving shared, benchmarking, documentation, transition, and
// reserved ranges available for SSRF into a deployment that routes them
// internally. The few anycast exceptions inside broader reserved blocks are
// not useful enough to web_fetch to weaken this boundary.
var nonPublicPrefixes = []netip.Prefix{
	netip.MustParsePrefix("0.0.0.0/8"),
	netip.MustParsePrefix("10.0.0.0/8"),
	netip.MustParsePrefix("100.64.0.0/10"),
	netip.MustParsePrefix("127.0.0.0/8"),
	netip.MustParsePrefix("169.254.0.0/16"),
	netip.MustParsePrefix("172.16.0.0/12"),
	netip.MustParsePrefix("192.0.0.0/24"),
	netip.MustParsePrefix("192.0.2.0/24"),
	netip.MustParsePrefix("192.88.99.0/24"),
	netip.MustParsePrefix("192.168.0.0/16"),
	netip.MustParsePrefix("198.18.0.0/15"),
	netip.MustParsePrefix("198.51.100.0/24"),
	netip.MustParsePrefix("203.0.113.0/24"),
	netip.MustParsePrefix("240.0.0.0/4"),
	netip.MustParsePrefix("64:ff9b:1::/48"),
	netip.MustParsePrefix("100::/64"),
	netip.MustParsePrefix("100:0:0:1::/64"),
	netip.MustParsePrefix("2001::/23"),
	netip.MustParsePrefix("2001:db8::/32"),
	netip.MustParsePrefix("2002::/16"),
	netip.MustParsePrefix("3fff::/20"),
	netip.MustParsePrefix("5f00::/16"),
	netip.MustParsePrefix("fc00::/7"),
	netip.MustParsePrefix("fec0::/10"),
	netip.MustParsePrefix("fe80::/10"),
}
