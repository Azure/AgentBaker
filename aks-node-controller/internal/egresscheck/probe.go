package egresscheck

import (
	"cmp"
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"regexp"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/Azure/agentbaker/aks-node-controller/common"
	"golang.org/x/net/http/httpproxy"
)

const (
	// Immutable linux/amd64 config blob path of oss/kubernetes/pause:3.6 on MCR.
	mcrDataDiscoveryPath      = "/v2/oss/kubernetes/pause/blobs/sha256:7b178dc69474dd40a6471673c620079746e086c341b373fa723c09e043a5b911"
	defaultProbeTimeout       = 5 * time.Second
	invalidProxySentinelHost  = "invalid-proxy.invalid"
	invalidHTTPProxySentinel  = "http://" + invalidProxySentinelHost + ":1"
	invalidHTTPSProxySentinel = "https://" + invalidProxySentinelHost + ":1"
)

var (
	errInvalidProxyURL  = errors.New("invalid proxy url")
	errProxyConnectFail = errors.New("proxy connect failed")
	mcrDataLabelRe      = regexp.MustCompile(`^[a-z0-9-]{1,63}$`)
)

func effectiveProxyConfig(cfg Config) httpproxy.Config {
	if cfg.ProxyResolved {
		return httpproxy.Config{HTTPProxy: cfg.HTTPProxy, HTTPSProxy: cfg.HTTPSProxy, NoProxy: cfg.NoProxy}
	}
	return httpproxy.Config{
		HTTPProxy:  cmp.Or(cfg.HTTPProxy, os.Getenv("http_proxy"), os.Getenv("HTTP_PROXY")),
		HTTPSProxy: cmp.Or(cfg.HTTPSProxy, os.Getenv("https_proxy"), os.Getenv("HTTPS_PROXY")),
		NoProxy:    cmp.Or(cfg.NoProxy, os.Getenv("no_proxy"), os.Getenv("NO_PROXY")),
	}
}

func sanitizeProxyRaw(raw, sentinel string) string {
	if raw == "" {
		return ""
	}
	c := raw
	if !strings.Contains(c, "://") {
		c = "http://" + c
	}
	if u, err := url.Parse(c); err != nil || u.Host == "" {
		return sentinel
	}
	return raw
}

// normalizeNoProxy strips leading dots so httpproxy matches both apex and subdomains like curl.
func normalizeNoProxy(raw string) string {
	parts := strings.Split(raw, ",")
	for i, part := range parts {
		entry := strings.TrimSpace(part)
		if trimmed := strings.TrimLeft(entry, "."); trimmed != "" {
			entry = trimmed
		}
		parts[i] = entry
	}
	return strings.Join(parts, ",")
}

// proxyFunc compiles an httpproxy selector. Malformed proxy URLs use a sentinel so
// NO_PROXY bypass still wins and matched errors never leak proxy credentials.
func proxyFunc(cfg httpproxy.Config) func(*http.Request) (*url.URL, error) {
	cfg.HTTPProxy = sanitizeProxyRaw(cfg.HTTPProxy, invalidHTTPProxySentinel)
	cfg.HTTPSProxy = sanitizeProxyRaw(cfg.HTTPSProxy, invalidHTTPSProxySentinel)
	cfg.NoProxy = normalizeNoProxy(cfg.NoProxy)
	hpFn := cfg.ProxyFunc()
	return func(req *http.Request) (*url.URL, error) {
		if req == nil || req.URL == nil {
			return nil, nil
		}
		u, err := hpFn(req.URL)
		if err != nil || (u != nil && u.Hostname() == invalidProxySentinelHost) {
			return nil, errInvalidProxyURL
		}
		return u, nil
	}
}

type probeResult struct{ checked, blocked, incomplete []string }

type prober struct {
	proxy        httpproxy.Config
	probeTimeout time.Duration
	rootCAs      *x509.CertPool
	dialContext  func(ctx context.Context, network, addr string) (net.Conn, error)
}

func shouldSkipMCRCDNAlias(proxyFn func(*http.Request) (*url.URL, error)) bool {
	for _, host := range []string{mcrCDNAliasHost, mcrPublicHost} {
		if u, err := proxyFn(&http.Request{URL: &url.URL{Scheme: "https", Host: host}}); err == nil && u != nil {
			return true
		}
	}
	return false
}

func (p *prober) run(ctx context.Context, plan endpointPlan) probeResult {
	proxyFn := proxyFunc(p.proxy)
	urls := make([]string, 0, len(plan.urls))
	for _, rawURL := range plan.urls {
		if rawURL == mcrCDNAliasURL && shouldSkipMCRCDNAlias(proxyFn) {
			continue
		}
		urls = append(urls, rawURL)
	}
	blockedByIdx := make([]string, len(urls))
	var (
		wg      sync.WaitGroup
		dataRes probeResult
	)
	for i, rawURL := range urls {
		wg.Go(func() {
			hostHeader := ""
			if rawURL == mcrCDNAliasURL {
				hostHeader = mcrPublicHost
			}
			blockedByIdx[i] = p.probeEndpoint(ctx, proxyFn, rawURL, hostHeader)
		})
	}
	if plan.mcrBase != "" {
		wg.Go(func() { dataRes = p.probeMCRDataEndpoint(ctx, proxyFn, plan.mcrBase) })
	}
	wg.Wait()

	res := probeResult{checked: urls}
	for _, b := range blockedByIdx {
		if b != "" {
			res.blocked = append(res.blocked, b)
		}
	}
	res.checked = append(res.checked, dataRes.checked...)
	res.blocked = append(res.blocked, dataRes.blocked...)
	res.incomplete = append(res.incomplete, dataRes.incomplete...)
	return res
}

func (p *prober) probeEndpoint(ctx context.Context, proxyFn func(*http.Request) (*url.URL, error), targetURL, hostHeader string) string {
	if _, _, err := p.roundTrip(ctx, proxyFn, http.MethodHead, targetURL, hostHeader); err != nil {
		return fmt.Sprintf("%s: %s", targetURL, classifyProbeError(err))
	}
	return ""
}

// roundTrip executes one non-redirect-following request and closes the body immediately.
func (p *prober) roundTrip(ctx context.Context, proxyFn func(*http.Request) (*url.URL, error), method, targetURL, hostHeader string) (int, string, error) {
	to := cmp.Or(p.probeTimeout, defaultProbeTimeout)
	reqCtx, cancel := context.WithTimeout(ctx, to)
	defer cancel()
	req, err := http.NewRequestWithContext(reqCtx, method, targetURL, nil)
	if err != nil {
		return 0, "", err
	}
	if hostHeader != "" {
		req.Host = hostHeader
	}
	tr := common.NewBaseTransport(common.HTTPTransportOptions{
		DialTimeout: to, TLSHandshakeTimeout: to, ResponseHeaderTimeout: to,
		TLSConfig: &tls.Config{MinVersion: tls.VersionTLS12, RootCAs: p.rootCAs, ServerName: hostHeader},
	})
	tr.Proxy, tr.DisableKeepAlives, tr.ForceAttemptHTTP2 = proxyFn, true, true
	tr.OnProxyConnectResponse = func(_ context.Context, _ *url.URL, _ *http.Request, res *http.Response) error {
		if res.StatusCode != http.StatusOK {
			return errProxyConnectFail
		}
		return nil
	}
	if p.dialContext != nil {
		tr.DialContext = p.dialContext
	}
	defer tr.CloseIdleConnections()
	resp, err := tr.RoundTrip(req)
	if err != nil {
		return 0, "", err
	}
	_ = resp.Body.Close()
	return resp.StatusCode, resp.Header.Get("Location"), nil
}

func (p *prober) probeMCRDataEndpoint(ctx context.Context, proxyFn func(*http.Request) (*url.URL, error), mcrBase string) probeResult {
	incomplete := func(reason string) probeResult {
		return probeResult{incomplete: []string{fmt.Sprintf("https://*.data.%s: %s", mcrBase, reason)}}
	}
	status, location, err := p.roundTrip(ctx, proxyFn, http.MethodGet, "https://"+mcrBase+mcrDataDiscoveryPath, "")
	if err != nil {
		return incomplete(classifyProbeError(err))
	}
	if status < 300 || status >= 400 {
		return incomplete(fmt.Sprintf("HTTP %d without https redirect", status))
	}
	host, reason := extractAndValidateMCRDataHost(location, mcrBase, status)
	if reason != "" {
		return incomplete(reason)
	}
	targetURL := "https://" + host
	res := probeResult{checked: []string{targetURL}}
	if blocked := p.probeEndpoint(ctx, proxyFn, targetURL, ""); blocked != "" {
		res.blocked = []string{blocked}
	}
	return res
}

// extractAndValidateMCRDataHost extracts only the lowercased hostname from an https://
// Location header matching ^[a-z0-9-]{1,63}\.data\.<mcrBase>$, discarding SAS query params.
func extractAndValidateMCRDataHost(location, mcrBase string, statusCode int) (string, string) {
	if len(location) < len("https://") || !strings.EqualFold(location[:len("https://")], "https://") {
		return "", fmt.Sprintf("HTTP %d without https redirect", statusCode)
	}
	u, err := url.Parse(location)
	if err != nil || !strings.EqualFold(u.Scheme, "https") || u.User != nil {
		return "", "invalid redirect host"
	}
	if port := u.Port(); port != "" && port != "443" {
		return "", "invalid redirect host"
	}
	host := strings.ToLower(u.Hostname())
	if host == "" || strings.Contains(host, ":") || net.ParseIP(host) != nil {
		return "", "invalid redirect host"
	}
	suffix := ".data." + strings.ToLower(mcrBase)
	if !strings.HasSuffix(host, suffix) {
		return "", "unexpected redirect host"
	}
	if !mcrDataLabelRe.MatchString(strings.TrimSuffix(host, suffix)) {
		return "", "invalid redirect host"
	}
	return host, ""
}

// classifyProbeError maps any error into a bounded static class so credentials,
// signed URLs, and raw TLS strings never reach telemetry or logs.
func classifyProbeError(err error) string {
	switch {
	case err == nil:
		return ""
	case errors.Is(err, errInvalidProxyURL):
		return "invalid_proxy_url"
	case errors.Is(err, errProxyConnectFail):
		return "proxy_connect_error"
	case errors.Is(err, context.Canceled):
		return "canceled"
	}
	if opErr, ok := errors.AsType[*net.OpError](err); ok && opErr.Op == "proxyconnect" {
		return "proxy_connect_error"
	}
	if dnsErr, ok := errors.AsType[*net.DNSError](err); ok {
		if dnsErr.IsTimeout {
			return "dns_timeout"
		}
		return "dns_error"
	}
	if netErr, ok := errors.AsType[net.Error](err); errors.Is(err, context.DeadlineExceeded) || (ok && netErr.Timeout()) {
		return "timeout"
	}
	if errors.As(err, new(x509.UnknownAuthorityError)) ||
		errors.As(err, new(x509.HostnameError)) ||
		errors.As(err, new(x509.CertificateInvalidError)) ||
		errors.As(err, new(tls.RecordHeaderError)) ||
		errors.As(err, new(tls.AlertError)) {
		return "tls_error"
	}
	switch {
	case errors.Is(err, syscall.ECONNREFUSED):
		return "connection_refused"
	case errors.Is(err, syscall.ECONNRESET):
		return "connection_reset"
	case errors.Is(err, syscall.ENETUNREACH) || errors.Is(err, syscall.EHOSTUNREACH):
		return "network_unreachable"
	case errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF):
		return "connection_closed"
	}
	urlErr, isURLErr := errors.AsType[*url.Error](err)
	msg := err.Error()
	if isURLErr {
		msg = ""
		if urlErr.Err != nil {
			msg = urlErr.Err.Error()
		}
	}
	switch msg = strings.ToLower(msg); {
	case strings.Contains(msg, "proxyconnect"):
		return "proxy_connect_error"
	case strings.Contains(msg, "tls:") || strings.Contains(msg, "x509:"):
		return "tls_error"
	case strings.Contains(msg, "eof"):
		return "connection_closed"
	case isURLErr:
		return "connect_error"
	default:
		return "probe_error"
	}
}
