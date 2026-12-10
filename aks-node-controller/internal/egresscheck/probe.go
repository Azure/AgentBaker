package egresscheck

import (
	"bufio"
	"cmp"
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/base64"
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
	// mcrDataDiscoveryPath is the immutable linux/amd64 config blob path of
	// oss/kubernetes/pause:3.6 on MCR. A blob GET redirects to the regional data endpoint.
	mcrDataDiscoveryPath = "/v2/oss/kubernetes/pause/blobs/sha256:7b178dc69474dd40a6471673c620079746e086c341b373fa723c09e043a5b911"

	defaultProbeTimeout    = 5 * time.Second
	maxResponseHeaderBytes = 64 << 10

	invalidProxySentinelHost  = "invalid-proxy.invalid"
	invalidHTTPProxySentinel  = "http://" + invalidProxySentinelHost + ":1"
	invalidHTTPSProxySentinel = "https://" + invalidProxySentinelHost + ":1"
)

var (
	errInvalidProxyURL  = errors.New("invalid proxy url")
	errProxyConnectFail = errors.New("proxy connect failed")

	mcrDataLabelRe = regexp.MustCompile(`^[a-z0-9-]{1,63}$`)
)

func effectiveProxyConfig(cfg Config) httpproxy.Config {
	if cfg.ProxyResolved {
		return httpproxy.Config{
			HTTPProxy:  cfg.HTTPProxy,
			HTTPSProxy: cfg.HTTPSProxy,
			NoProxy:    cfg.NoProxy,
		}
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
	candidate := raw
	if !strings.Contains(candidate, "://") {
		candidate = "http://" + candidate
	}
	u, err := url.Parse(candidate)
	if err != nil || u.Host == "" {
		return sentinel
	}
	return raw
}

// proxyFunc compiles one httpproxy.Config selector for outbound probes.
// Any malformed HTTPProxy/HTTPSProxy is replaced with an internal sentinel URL so
// NO_PROXY bypass still wins in a single pass, and a matched malformed proxy yields
// errInvalidProxyURL without leaking proxy credentials.
func proxyFunc(cfg httpproxy.Config) func(*http.Request) (*url.URL, error) {
	cfg.HTTPProxy = sanitizeProxyRaw(cfg.HTTPProxy, invalidHTTPProxySentinel)
	cfg.HTTPSProxy = sanitizeProxyRaw(cfg.HTTPSProxy, invalidHTTPSProxySentinel)
	hpFn := cfg.ProxyFunc()

	return func(req *http.Request) (*url.URL, error) {
		if req == nil || req.URL == nil {
			return nil, nil
		}
		u, err := hpFn(req.URL)
		if err != nil {
			return nil, errInvalidProxyURL
		}
		if u != nil && u.Hostname() == invalidProxySentinelHost {
			return nil, errInvalidProxyURL
		}
		return u, nil
	}
}

// probeResult captures the outcome of probing every endpoint in an endpointPlan.
type probeResult struct {
	checked    []string
	blocked    []string
	incomplete []string
}

// prober executes parallel egress endpoint checks.
type prober struct {
	proxy        httpproxy.Config
	probeTimeout time.Duration
	rootCAs      *x509.CertPool
	dialContext  func(ctx context.Context, network, addr string) (net.Conn, error)
}

func (p *prober) timeout() time.Duration {
	if p.probeTimeout > 0 {
		return p.probeTimeout
	}
	return defaultProbeTimeout
}

func (p *prober) dial(ctx context.Context, network, addr string) (net.Conn, error) {
	if p.dialContext != nil {
		return p.dialContext(ctx, network, addr)
	}
	return (&net.Dialer{Timeout: p.timeout()}).DialContext(ctx, network, addr)
}

func (p *prober) newTransport(serverName string, proxyFn func(*http.Request) (*url.URL, error)) *http.Transport {
	to := p.timeout()
	tlsCfg := &tls.Config{
		MinVersion: tls.VersionTLS12,
		RootCAs:    p.rootCAs,
	}
	if serverName != "" {
		tlsCfg.ServerName = serverName
	}

	tr := common.NewBaseTransport(common.HTTPTransportOptions{
		DialTimeout:           to,
		TLSHandshakeTimeout:   to,
		ResponseHeaderTimeout: to,
		TLSConfig:             tlsCfg,
	})
	tr.Proxy = proxyFn
	tr.DisableKeepAlives = true
	tr.ForceAttemptHTTP2 = true
	tr.OnProxyConnectResponse = func(_ context.Context, _ *url.URL, _ *http.Request, connectRes *http.Response) error {
		if connectRes.StatusCode != http.StatusOK {
			return errProxyConnectFail
		}
		return nil
	}
	if p.dialContext != nil {
		tr.DialContext = p.dialContext
	}
	return tr
}

// run probes all endpoints in plan concurrently with a single attempt each.
func (p *prober) run(ctx context.Context, plan endpointPlan) probeResult {
	var res probeResult

	proxyFn := proxyFunc(p.proxy)
	blockedByIndex := make([]string, len(plan.urls))
	var (
		wg      sync.WaitGroup
		dataRes probeResult
	)

	for i, rawURL := range plan.urls {
		wg.Go(func() {
			if rawURL == mcrCDNAliasURL {
				blockedByIndex[i] = p.probeEndpoint(ctx, proxyFn, rawURL, mcrPublicHost)
			} else {
				blockedByIndex[i] = p.probeEndpoint(ctx, proxyFn, rawURL, "")
			}
		})
	}

	if plan.probeMCRData && plan.mcrBase != "" {
		wg.Go(func() {
			dataRes = p.probeMCRDataEndpoint(ctx, proxyFn, plan.mcrBase)
		})
	}

	wg.Wait()

	res.checked = append(res.checked, plan.urls...)
	for _, b := range blockedByIndex {
		if b != "" {
			res.blocked = append(res.blocked, b)
		}
	}
	res.checked = append(res.checked, dataRes.checked...)
	res.blocked = append(res.blocked, dataRes.blocked...)
	res.incomplete = append(res.incomplete, dataRes.incomplete...)

	return res
}

// probeEndpoint sends a single HEAD request via Transport.RoundTrip. Any HTTP response
// (including 3xx with a malformed Location header) counts as reachable.
// Returns "" when reachable, or "<targetURL>: <bounded error class>" when unreachable.
func (p *prober) probeEndpoint(ctx context.Context, proxyFn func(*http.Request) (*url.URL, error), targetURL, hostHeader string) string {
	reqCtx, cancel := context.WithTimeout(ctx, p.timeout())
	defer cancel()

	req, err := http.NewRequestWithContext(reqCtx, http.MethodHead, targetURL, nil)
	if err != nil {
		return fmt.Sprintf("%s: %s", targetURL, classifyProbeError(err))
	}
	if hostHeader != "" {
		req.Host = hostHeader
		proxyURL, proxyErr := proxyFn(req)
		if proxyErr != nil {
			return fmt.Sprintf("%s: %s", targetURL, classifyProbeError(proxyErr))
		}
		if proxyURL != nil && strings.EqualFold(proxyURL.Scheme, "https") {
			if tunnelErr := p.headViaHTTPSProxyWithSNI(reqCtx, proxyURL, req, hostHeader); tunnelErr != nil {
				return fmt.Sprintf("%s: %s", targetURL, classifyProbeError(tunnelErr))
			}
			return ""
		}
	}

	transport := p.newTransport(hostHeader, proxyFn)
	defer transport.CloseIdleConnections()

	resp, err := transport.RoundTrip(req)
	if err != nil {
		return fmt.Sprintf("%s: %s", targetURL, classifyProbeError(err))
	}
	_ = resp.Body.Close()
	return ""
}

// headViaHTTPSProxyWithSNI dials an https:// proxy using the proxy's own TLS ServerName,
// establishes a CONNECT tunnel to req.URL.Host, performs a separate inner TLS handshake
// verified against originSNI, and executes a single HEAD request.
func (p *prober) headViaHTTPSProxyWithSNI(ctx context.Context, proxyURL *url.URL, req *http.Request, originSNI string) error {
	proxyAddr := urlDialAddr(proxyURL)
	targetAddr := urlDialAddr(req.URL)

	rawConn, err := p.dial(ctx, "tcp", proxyAddr)
	if err != nil {
		return err
	}
	defer func() { _ = rawConn.Close() }()
	if dl, ok := ctx.Deadline(); ok {
		_ = rawConn.SetDeadline(dl)
	}

	outerConn := tls.Client(rawConn, &tls.Config{
		MinVersion: tls.VersionTLS12,
		RootCAs:    p.rootCAs,
		ServerName: proxyURL.Hostname(),
	})
	if err = outerConn.HandshakeContext(ctx); err != nil {
		return err
	}

	connectReq := &http.Request{
		Method: http.MethodConnect,
		URL:    &url.URL{Opaque: targetAddr},
		Host:   targetAddr,
		Header: make(http.Header),
	}
	if proxyURL.User != nil {
		pass, _ := proxyURL.User.Password()
		cred := base64.StdEncoding.EncodeToString([]byte(proxyURL.User.Username() + ":" + pass))
		connectReq.Header.Set("Proxy-Authorization", "Basic "+cred)
	}
	if err = connectReq.Write(outerConn); err != nil {
		return errProxyConnectFail
	}
	connectResp, err := http.ReadResponse(bufio.NewReader(io.LimitReader(outerConn, maxResponseHeaderBytes)), connectReq)
	if err != nil {
		return errProxyConnectFail
	}
	_ = connectResp.Body.Close()
	if connectResp.StatusCode != http.StatusOK {
		return errProxyConnectFail
	}

	innerConn := tls.Client(outerConn, &tls.Config{
		MinVersion: tls.VersionTLS12,
		RootCAs:    p.rootCAs,
		ServerName: originSNI,
	})
	if err = innerConn.HandshakeContext(ctx); err != nil {
		return err
	}
	defer func() { _ = innerConn.Close() }()

	if err = req.Write(innerConn); err != nil {
		return err
	}
	resp, err := http.ReadResponse(bufio.NewReader(io.LimitReader(innerConn, maxResponseHeaderBytes)), req)
	if err != nil {
		return err
	}
	_ = resp.Body.Close()
	return nil
}

func urlDialAddr(u *url.URL) string {
	port := u.Port()
	if port == "" {
		port = "443"
	}
	return net.JoinHostPort(u.Hostname(), port)
}

// probeMCRDataEndpoint discovers the regional *.data.<mcr_base> host via a single
// non-redirect-following GET and probes it. Query parameters (signed SAS tokens) are
// discarded immediately and never recorded in telemetry or error strings.
func (p *prober) probeMCRDataEndpoint(ctx context.Context, proxyFn func(*http.Request) (*url.URL, error), mcrBase string) probeResult {
	discoveryURL := "https://" + mcrBase + mcrDataDiscoveryPath
	incompleteEntry := func(reason string) probeResult {
		return probeResult{incomplete: []string{fmt.Sprintf("https://*.data.%s: %s", mcrBase, reason)}}
	}

	transport := p.newTransport("", proxyFn)
	defer transport.CloseIdleConnections()

	reqCtx, cancel := context.WithTimeout(ctx, p.timeout())
	defer cancel()

	req, err := http.NewRequestWithContext(reqCtx, http.MethodGet, discoveryURL, nil)
	if err != nil {
		return incompleteEntry(classifyProbeError(err))
	}

	resp, err := transport.RoundTrip(req)
	if err != nil {
		return incompleteEntry(classifyProbeError(err))
	}
	_ = resp.Body.Close()

	if resp.StatusCode < 300 || resp.StatusCode >= 400 {
		return incompleteEntry(fmt.Sprintf("HTTP %d without https redirect", resp.StatusCode))
	}

	location := resp.Header.Get("Location")
	host, reason := extractAndValidateMCRDataHost(location, mcrBase, resp.StatusCode)
	if reason != "" {
		return incompleteEntry(reason)
	}

	targetURL := "https://" + host
	res := probeResult{checked: []string{targetURL}}
	if blocked := p.probeEndpoint(ctx, proxyFn, targetURL, ""); blocked != "" {
		res.blocked = []string{blocked}
	}
	return res
}

// extractAndValidateMCRDataHost extracts only the lowercased hostname from an https://
// Location header and verifies it matches ^[a-z0-9-]{1,63}\.data\.<mcrBase>$.
// It discards path, query string, fragment, and credentials immediately and never
// embeds raw parse errors in returned reasons so signed SAS tokens cannot leak.
func extractAndValidateMCRDataHost(location, mcrBase string, statusCode int) (string, string) {
	const httpsPrefix = "https://"
	if len(location) < len(httpsPrefix) || !strings.EqualFold(location[:len(httpsPrefix)], httpsPrefix) {
		return "", fmt.Sprintf("HTTP %d without https redirect", statusCode)
	}
	u, err := url.Parse(location)
	if err != nil || !strings.EqualFold(u.Scheme, "https") {
		return "", "invalid redirect host"
	}
	if u.User != nil {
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
	label := strings.TrimSuffix(host, suffix)
	if !mcrDataLabelRe.MatchString(label) {
		return "", "invalid redirect host"
	}
	return host, ""
}

// classifyProbeError maps any transport/network error into a static, bounded string class.
// It NEVER returns err.Error() or url.Error strings so proxy credentials, signed URLs,
// and multi-KB TLS messages can never reach telemetry or logs.
func classifyProbeError(err error) string {
	if err == nil {
		return ""
	}
	if errors.Is(err, errInvalidProxyURL) {
		return "invalid_proxy_url"
	}
	if errors.Is(err, errProxyConnectFail) {
		return "proxy_connect_error"
	}
	if errors.Is(err, context.Canceled) {
		return "canceled"
	}
	if dnsErr, ok := errors.AsType[*net.DNSError](err); ok {
		if dnsErr.IsTimeout {
			return "dns_timeout"
		}
		return "dns_error"
	}
	if errors.Is(err, context.DeadlineExceeded) {
		return "timeout"
	}
	if netErr, ok := errors.AsType[net.Error](err); ok && netErr.Timeout() {
		return "timeout"
	}

	if _, ok := errors.AsType[x509.UnknownAuthorityError](err); ok {
		return "tls_error"
	}
	if _, ok := errors.AsType[x509.HostnameError](err); ok {
		return "tls_error"
	}
	if _, ok := errors.AsType[x509.CertificateInvalidError](err); ok {
		return "tls_error"
	}
	if _, ok := errors.AsType[tls.RecordHeaderError](err); ok {
		return "tls_error"
	}
	if _, ok := errors.AsType[tls.AlertError](err); ok {
		return "tls_error"
	}

	if errors.Is(err, syscall.ECONNREFUSED) {
		return "connection_refused"
	}
	if errors.Is(err, syscall.ECONNRESET) {
		return "connection_reset"
	}
	if errors.Is(err, syscall.ENETUNREACH) || errors.Is(err, syscall.EHOSTUNREACH) {
		return "network_unreachable"
	}
	if errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) {
		return "connection_closed"
	}

	if urlErr, ok := errors.AsType[*url.Error](err); ok {
		if inner := urlErr.Err; inner != nil {
			msg := strings.ToLower(inner.Error())
			switch {
			case strings.Contains(msg, "proxyconnect"):
				return "proxy_connect_error"
			case strings.Contains(msg, "tls:") || strings.Contains(msg, "x509:"):
				return "tls_error"
			case strings.Contains(msg, "eof"):
				return "connection_closed"
			}
		}
		return "connect_error"
	}

	return "probe_error"
}
