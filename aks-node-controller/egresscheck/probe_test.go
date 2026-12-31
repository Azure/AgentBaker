package egresscheck

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/base64"
	"io"
	"math/big"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"golang.org/x/net/http/httpproxy"
)

func newCert(t *testing.T, dnsNames []string, ips []net.IP) tls.Certificate {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	require.NoError(t, err)
	tmpl := &x509.Certificate{
		SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "test"},
		NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(time.Hour),
		KeyUsage: x509.KeyUsageDigitalSignature | x509.KeyUsageCertSign, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
		BasicConstraintsValid: true, IsCA: true, DNSNames: dnsNames, IPAddresses: ips,
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	require.NoError(t, err)
	return tls.Certificate{Certificate: [][]byte{der}, PrivateKey: key}
}

func newTLSServer(t *testing.T, h http.Handler, cert tls.Certificate) *httptest.Server {
	t.Helper()
	srv := httptest.NewUnstartedServer(h)
	srv.TLS = &tls.Config{Certificates: []tls.Certificate{cert}, MinVersion: tls.VersionTLS12}
	srv.StartTLS()
	t.Cleanup(srv.Close)
	return srv
}

func newHostDialer(routes map[string]string) func(context.Context, string, string) (net.Conn, error) {
	d := &net.Dialer{Timeout: 2 * time.Second}
	return func(ctx context.Context, network, addr string) (net.Conn, error) {
		if host, _, err := net.SplitHostPort(addr); err == nil {
			if target, ok := routes[strings.ToLower(host)]; ok {
				return d.DialContext(ctx, network, target)
			}
		}
		return d.DialContext(ctx, network, addr)
	}
}

func newConnectProxy(originAddr string, gotAuth, gotHost *atomic.Value) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodConnect {
			http.Error(w, "CONNECT only", http.StatusMethodNotAllowed)
			return
		}
		if gotAuth != nil {
			gotAuth.Store(r.Header.Get("Proxy-Authorization"))
		}
		if gotHost != nil {
			prev, _ := gotHost.Load().(string)
			gotHost.Store(prev + r.Host + ";")
		}
		dest, err := net.DialTimeout("tcp", originAddr, 2*time.Second)
		if err != nil {
			http.Error(w, "dial failed", http.StatusBadGateway)
			return
		}
		hj, ok := w.(http.Hijacker)
		if !ok {
			_ = dest.Close()
			return
		}
		client, bufRW, err := hj.Hijack()
		if err != nil {
			_ = dest.Close()
			return
		}
		_, _ = client.Write([]byte("HTTP/1.1 200 Connection Established\r\n\r\n"))
		go func() { _, _ = io.Copy(dest, bufRW); _ = dest.Close() }()
		go func() { _, _ = io.Copy(client, dest); _ = client.Close() }()
	})
}

func TestProxyResolutionAndRouting(t *testing.T) {
	t.Setenv("NO_PROXY", "*")
	t.Setenv("HTTPS_PROXY", "http://env-https:8443")
	mcrU, _ := url.Parse("https://mcr.microsoft.com")

	assert.Empty(t, normalizeNoProxy(""))
	assert.Equal(t, "mcr.microsoft.com,example.org:443,*,10.0.0.0/8", normalizeNoProxy(" .mcr.microsoft.com , ..example.org:443 , * , 10.0.0.0/8 "))
	assert.Equal(t, ".", normalizeNoProxy("."))

	fn := proxyFunc(httpproxy.Config{HTTPProxy: "http://p:8080", HTTPSProxy: "http://p:8443", NoProxy: ".mcr.microsoft.com, .example.org:443, 10.0.0.0/8"})
	for _, tc := range [][2]string{
		{"https://mcr.microsoft.com", ""}, {"https://westus2.data.mcr.microsoft.com", ""},
		{"https://example.org:443", ""}, {"https://sub.example.org:443", ""}, {"https://10.1.2.3", ""},
		{"https://management.azure.com", "p:8443"}, {"https://notmcr.microsoft.com", "p:8443"},
		{"https://example.org:8443", "p:8443"}, {"http://management.azure.com", "p:8080"},
	} {
		u, _ := url.Parse(tc[0])
		g, e := fn(&http.Request{URL: u})
		require.NoError(t, e, tc[0])
		if tc[1] == "" {
			assert.Nil(t, g, tc[0])
		} else {
			require.NotNil(t, g, tc[0])
			assert.Equal(t, tc[1], g.Host)
		}
	}
	got, err := proxyFunc(httpproxy.Config{HTTPProxy: "http://p:8080"})(&http.Request{URL: mcrU})
	require.NoError(t, err)
	assert.Nil(t, got)

	badFn := proxyFunc(httpproxy.Config{HTTPSProxy: "http://u:TOPSECRET@bad\x7fp:8080", NoProxy: "bypass.example.com"})
	bypassU, _ := url.Parse("https://sub.bypass.example.com")
	got, err = badFn(&http.Request{URL: bypassU})
	require.NoError(t, err)
	assert.Nil(t, got)
	_, err = badFn(&http.Request{URL: mcrU})
	require.ErrorIs(t, err, errInvalidProxyURL)
	assert.NotContains(t, err.Error(), "TOPSECRET")
}

func TestProbeEndpointsCDNAliasAndProxies(t *testing.T) {
	// Any HTTP status & malformed 302 Location are reachable via HEAD.
	for _, tc := range []struct {
		status int
		loc    string
	}{{200, ""}, {403, ""}, {503, ""}, {302, "://bad"}} {
		var method atomic.Value
		srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			method.Store(r.Method)
			if tc.loc != "" {
				w.Header().Set("Location", tc.loc)
			}
			w.WriteHeader(tc.status)
		}))
		pool := x509.NewCertPool()
		pool.AddCert(srv.Certificate())
		res := (&prober{rootCAs: pool, probeTimeout: 2 * time.Second}).run(t.Context(), endpointPlan{urls: []string{srv.URL}})
		srv.Close()
		assert.Equal(t, http.MethodHead, method.Load())
		assert.Empty(t, res.blocked)
	}

	// Refused + timeout blocked.
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	silentLn, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	defer func() { _ = silentLn.Close() }()
	closedAddr := ln.Addr().String()
	require.NoError(t, ln.Close())
	go func() {
		if c, aErr := silentLn.Accept(); aErr == nil {
			time.Sleep(400 * time.Millisecond)
			_ = c.Close()
		}
	}()
	res := (&prober{probeTimeout: 100 * time.Millisecond}).run(t.Context(), endpointPlan{urls: []string{"https://" + closedAddr, "https://" + silentLn.Addr().String()}})
	assert.Equal(t, []string{"https://" + closedAddr + ": connection_refused", "https://" + silentLn.Addr().String() + ": timeout"}, res.blocked)

	// Shared certs for direct CDN alias, HTTP CONNECT proxy, and HTTPS CONNECT proxy tests.
	const secretEsc, secretDec = "p%40ss!secret", "p@ss!secret"
	wantAuth := "Basic " + base64.StdEncoding.EncodeToString([]byte("alice:"+secretDec))
	proxyCert := newCert(t, nil, []net.IP{net.ParseIP("127.0.0.1")})
	originCert := newCert(t, []string{mcrPublicHost}, nil)
	wrongCert := newCert(t, []string{"wrong.example.com"}, nil)
	pX509, _ := x509.ParseCertificate(proxyCert.Certificate[0])
	oX509, _ := x509.ParseCertificate(originCert.Certificate[0])
	pool := x509.NewCertPool()
	pool.AddCert(pX509)
	pool.AddCert(oX509)

	var gotHost, gotSNI, connectHosts, gotAuth atomic.Value
	origin := newTLSServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotHost.Store(r.Host)
		if r.TLS != nil {
			gotSNI.Store(r.TLS.ServerName)
		}
		w.WriteHeader(200)
	}), originCert)
	wrongOrigin := newTLSServer(t, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(200) }), wrongCert)

	// Direct CDN alias sends mcr.microsoft.com Host + SNI; proxied skips CDN alias.
	res = (&prober{
		rootCAs: pool, probeTimeout: 2 * time.Second,
		dialContext: newHostDialer(map[string]string{mcrCDNAliasHost: origin.Listener.Addr().String()}),
		proxy:       httpproxy.Config{HTTPSProxy: "http://u:SECRET@127.0.0.1:1", NoProxy: mcrCDNAliasHost + "," + mcrPublicHost},
	}).run(t.Context(), endpointPlan{urls: []string{mcrCDNAliasURL}})
	assert.Empty(t, res.blocked)
	assert.Equal(t, mcrPublicHost, gotHost.Load())
	assert.Equal(t, mcrPublicHost, gotSNI.Load())

	httpProxy := httptest.NewServer(newConnectProxy(origin.Listener.Addr().String(), nil, &connectHosts))
	defer httpProxy.Close()
	res = (&prober{rootCAs: pool, probeTimeout: 2 * time.Second, proxy: httpproxy.Config{HTTPSProxy: httpProxy.URL}}).
		run(t.Context(), endpointPlan{urls: []string{mcrCDNAliasURL, "https://" + mcrPublicHost}})
	assert.Equal(t, []string{"https://" + mcrPublicHost}, res.checked)
	assert.Empty(t, res.blocked)
	seen, _ := connectHosts.Load().(string)
	assert.NotContains(t, seen, mcrCDNAliasHost)
	assert.Contains(t, seen, mcrPublicHost+":443")

	// HTTPS CONNECT proxy success + Basic auth; proxy & origin failure attribution without credential leakage.
	// The proxy may advertise h2 and http/1.1 via ALPN, but CONNECT must stay HTTP/1.1 either way.
	for _, alpn := range [][]string{{"http/1.1"}, {"h2", "http/1.1"}} {
		gotAuth = atomic.Value{}
		cfg := &tls.Config{Certificates: []tls.Certificate{proxyCert}, MinVersion: tls.VersionTLS12, NextProtos: alpn}
		tlsProxy := httptest.NewUnstartedServer(newConnectProxy(origin.Listener.Addr().String(), &gotAuth, nil))
		tlsProxy.TLS = cfg
		tlsProxy.StartTLS()
		res = (&prober{rootCAs: pool, probeTimeout: 2 * time.Second, proxy: httpproxy.Config{HTTPSProxy: "https://alice:" + secretEsc + "@" + tlsProxy.Listener.Addr().String()}}).
			run(t.Context(), endpointPlan{urls: []string{"https://" + mcrPublicHost}})
		tlsProxy.Close()
		assert.Empty(t, res.blocked, "ALPN %v", alpn)
		assert.Equal(t, wantAuth, gotAuth.Load(), "ALPN %v", alpn)
	}

	badProxy := newTLSServer(t, newConnectProxy(origin.Listener.Addr().String(), nil, nil), wrongCert)
	badOriginProxy := newTLSServer(t, newConnectProxy(wrongOrigin.Listener.Addr().String(), nil, nil), proxyCert)
	rejectProxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusProxyAuthRequired)
		_, _ = w.Write([]byte("secret-banner"))
	}))
	defer rejectProxy.Close()
	for _, tc := range []struct {
		name, proxyURL, wantClass string
		dialFn                    func(context.Context, string, string) (net.Conn, error)
	}{
		{"bad proxy cert", "https://alice:" + secretEsc + "@" + badProxy.Listener.Addr().String(), "proxy_connect_error", nil},
		{"bad origin cert", "https://alice:" + secretEsc + "@" + badOriginProxy.Listener.Addr().String(), "tls_error", nil},
		{"non-200 CONNECT", "http://alice:" + secretEsc + "@" + strings.TrimPrefix(rejectProxy.URL, "http://"), "proxy_connect_error", nil},
		{"proxy DNS error", "http://alice:" + secretEsc + "@proxy.invalid:8080", "proxy_connect_error", func(context.Context, string, string) (net.Conn, error) {
			return nil, &net.DNSError{Err: "no such host"}
		}},
	} {
		r := (&prober{rootCAs: pool, probeTimeout: 2 * time.Second, dialContext: tc.dialFn, proxy: httpproxy.Config{HTTPSProxy: tc.proxyURL}}).
			run(t.Context(), endpointPlan{urls: []string{"https://" + mcrPublicHost}})
		require.Equal(t, []string{"https://" + mcrPublicHost + ": " + tc.wantClass}, r.blocked, tc.name)
		assert.NotContains(t, r.blocked[0], secretDec)
		assert.NotContains(t, r.blocked[0], secretEsc)
		assert.NotContains(t, r.blocked[0], "secret-banner")
	}
}

func TestProbeClassifiesSilentlyDroppedTraffic(t *testing.T) {
	silentTCP, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	t.Cleanup(func() { _ = silentTCP.Close() })
	silentDNS, err := net.ListenPacket("udp", "127.0.0.1:0")
	require.NoError(t, err)
	t.Cleanup(func() { _ = silentDNS.Close() })

	originalResolver := net.DefaultResolver
	t.Cleanup(func() { net.DefaultResolver = originalResolver })
	net.DefaultResolver = &net.Resolver{PreferGo: true, Dial: func(ctx context.Context, _, _ string) (net.Conn, error) {
		return (&net.Dialer{Resolver: originalResolver}).DialContext(ctx, "udp", silentDNS.LocalAddr().String())
	}}

	for _, tc := range []struct{ name, proxyURL, wantClass string }{
		{"proxy dial blocks", "http://alice:TOPSECRET@proxy.example.com:8080", "proxy_connect_error"},
		{"proxy TLS handshake blocks", "https://alice:TOPSECRET@" + silentTCP.Addr().String(), "proxy_connect_error"},
		{"direct DNS lookup blocks", "", "dns_timeout"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			res := (&prober{probeTimeout: 150 * time.Millisecond, proxy: httpproxy.Config{HTTPSProxy: tc.proxyURL}}).
				run(t.Context(), endpointPlan{urls: []string{"https://" + mcrPublicHost}})
			assert.Equal(t, []string{"https://" + mcrPublicHost + ": " + tc.wantClass}, res.blocked)
		})
	}
}

func TestProbeMCRDataDiscoveryAndErrorClassification(t *testing.T) {
	const sas = "sig=TOP_SECRET_SAS"
	regional := "westus2.data.mcr.microsoft.com"
	dataCert := newCert(t, []string{regional}, []net.IP{net.ParseIP("127.0.0.1")})
	mcrCert := newCert(t, []string{mcrPublicHost}, []net.IP{net.ParseIP("127.0.0.1")})
	dataSrv := newTLSServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		assert.Equal(t, http.MethodHead, r.Method)
		w.WriteHeader(http.StatusForbidden)
	}), dataCert)
	mcrSrv := newTLSServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		assert.Equal(t, mcrDataDiscoveryPath, r.URL.Path)
		w.Header().Set("Location", "HTTPS://"+strings.ToUpper(regional)+":443/blob?"+sas)
		w.WriteHeader(http.StatusTemporaryRedirect)
	}), mcrCert)
	pool := x509.NewCertPool()
	pool.AddCert(dataSrv.Certificate())
	pool.AddCert(mcrSrv.Certificate())

	res := (&prober{
		rootCAs: pool, probeTimeout: 2 * time.Second,
		dialContext: newHostDialer(map[string]string{mcrPublicHost: mcrSrv.Listener.Addr().String(), regional: dataSrv.Listener.Addr().String()}),
	}).run(t.Context(), endpointPlan{mcrBase: mcrPublicHost})
	assert.Equal(t, []string{"https://" + regional}, res.checked)
	assert.Empty(t, res.blocked)
	assert.Empty(t, res.incomplete)

	for _, tc := range []struct {
		status         int
		location, want string
	}{
		{200, "https://westus2.data.mcr.microsoft.com/b?" + sas, "HTTP 200 without https redirect"},
		{307, "http://westus2.data.mcr.microsoft.com/b?" + sas, "HTTP 307 without https redirect"},
		{302, "https://evil.example.com/b?" + sas, "unexpected redirect host"},
		{307, "https://a.b.data.mcr.microsoft.com/b?" + sas, "invalid redirect host"},
		{307, "https://u:p@westus2.data.mcr.microsoft.com:443/b?" + sas, "invalid redirect host"},
		{307, "https://westus2.data.mcr.microsoft.com:8443/b?" + sas, "invalid redirect host"},
		{307, "https://" + strings.Repeat("a", 64) + ".data.mcr.microsoft.com/b?" + sas, "invalid redirect host"},
	} {
		srv := newTLSServer(t, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Location", tc.location)
			w.WriteHeader(tc.status)
		}), mcrCert)
		r := (&prober{rootCAs: pool, probeTimeout: 2 * time.Second, dialContext: newHostDialer(map[string]string{mcrPublicHost: srv.Listener.Addr().String()})}).
			run(t.Context(), endpointPlan{mcrBase: mcrPublicHost})
		require.Equal(t, []string{"https://*.data.mcr.microsoft.com: " + tc.want}, r.incomplete)
		assert.NotContains(t, r.incomplete[0], sas)
	}

	for _, tc := range []struct {
		err  error
		want string
	}{
		{&net.DNSError{Err: "i/o timeout", IsTimeout: true, UnwrapErr: context.DeadlineExceeded}, "dns_timeout"},
		{&net.DNSError{Err: "no such host"}, "dns_error"},
		{&net.DNSError{Err: "canceled", UnwrapErr: context.Canceled}, "canceled"},
		{io.EOF, "connection_closed"}, {io.ErrUnexpectedEOF, "connection_closed"}, {tls.AlertError(40), "tls_error"},
		{&net.OpError{Op: "proxyconnect", Err: &net.DNSError{Err: "no such host"}}, "proxy_connect_error"},
		{&net.OpError{Op: "proxyconnect", Err: context.DeadlineExceeded}, "proxy_connect_error"},
		{&net.OpError{Op: "proxyconnect", Err: x509.UnknownAuthorityError{}}, "proxy_connect_error"},
		{&net.OpError{Op: "proxyconnect", Err: context.Canceled}, "canceled"},
	} {
		assert.Equal(t, tc.want, classifyProbeError(tc.err))
	}

	// Real TCP TLS 1.1 server alert (raw *net.OpError{Op: "remote error", Err: tls.alert}) -> tls_error.
	tls11 := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(200) }))
	tls11.TLS = &tls.Config{MaxVersion: tls.VersionTLS11}
	tls11.StartTLS()
	defer tls11.Close()
	p11 := x509.NewCertPool()
	p11.AddCert(tls11.Certificate())
	r11 := (&prober{rootCAs: p11, probeTimeout: 2 * time.Second}).run(t.Context(), endpointPlan{urls: []string{tls11.URL}})
	require.Equal(t, []string{tls11.URL + ": tls_error"}, r11.blocked)
}
