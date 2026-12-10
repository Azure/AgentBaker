package egresscheck

import (
	"bufio"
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

func newCertForDNSNames(t *testing.T, dnsNames ...string) (tls.Certificate, *x509.CertPool) {
	t.Helper()
	return newCertForTargets(t, dnsNames, []net.IP{net.ParseIP("127.0.0.1")})
}

func newCertForTargets(t *testing.T, dnsNames []string, ips []net.IP) (tls.Certificate, *x509.CertPool) {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	require.NoError(t, err)

	cn := "localhost"
	if len(dnsNames) > 0 {
		cn = dnsNames[0]
	}
	tmpl := &x509.Certificate{
		SerialNumber:          big.NewInt(1),
		Subject:               pkix.Name{CommonName: cn},
		NotBefore:             time.Now().Add(-time.Hour),
		NotAfter:              time.Now().Add(time.Hour),
		KeyUsage:              x509.KeyUsageDigitalSignature | x509.KeyUsageKeyEncipherment | x509.KeyUsageCertSign,
		ExtKeyUsage:           []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
		BasicConstraintsValid: true,
		IsCA:                  true,
		DNSNames:              dnsNames,
		IPAddresses:           ips,
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	require.NoError(t, err)

	cert, err := x509.ParseCertificate(der)
	require.NoError(t, err)
	pool := x509.NewCertPool()
	pool.AddCert(cert)

	return tls.Certificate{
		Certificate: [][]byte{der},
		PrivateKey:  key,
	}, pool
}

func newCustomTLSServer(t *testing.T, handler http.Handler, dnsNames ...string) (*httptest.Server, *x509.CertPool) {
	t.Helper()
	cert, pool := newCertForDNSNames(t, dnsNames...)
	srv := httptest.NewUnstartedServer(handler)
	srv.TLS = &tls.Config{
		Certificates: []tls.Certificate{cert},
		MinVersion:   tls.VersionTLS12,
	}
	srv.StartTLS()
	t.Cleanup(srv.Close)
	return srv, pool
}

// newHostDialer routes selected target hostnames to local test listener addresses.
func newHostDialer(routes map[string]string) func(context.Context, string, string) (net.Conn, error) {
	dialer := &net.Dialer{Timeout: 2 * time.Second}
	return func(ctx context.Context, network, addr string) (net.Conn, error) {
		host, _, err := net.SplitHostPort(addr)
		if err == nil {
			if target, ok := routes[strings.ToLower(host)]; ok {
				return dialer.DialContext(ctx, network, target)
			}
		}
		return dialer.DialContext(ctx, network, addr)
	}
}

// newConnectProxyHandler returns an http.Handler that tunnels HTTP CONNECT requests
// to originAddr using http.Hijacker (shared by both plain HTTP and HTTPS proxy fixtures).
func newConnectProxyHandler(originAddr string, gotAuth *atomic.Value) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodConnect {
			http.Error(w, "CONNECT only", http.StatusMethodNotAllowed)
			return
		}
		if gotAuth != nil {
			gotAuth.Store(r.Header.Get("Proxy-Authorization"))
		}
		destConn, err := net.DialTimeout("tcp", originAddr, 2*time.Second)
		if err != nil {
			http.Error(w, "dial failed", http.StatusBadGateway)
			return
		}
		hj, ok := w.(http.Hijacker)
		if !ok {
			_ = destConn.Close()
			return
		}
		clientConn, bufRW, err := hj.Hijack()
		if err != nil {
			_ = destConn.Close()
			return
		}
		_, _ = clientConn.Write([]byte("HTTP/1.1 200 Connection Established\r\n\r\n"))
		go func() {
			_, _ = io.Copy(destConn, bufRW)
			_ = destConn.Close()
		}()
		go func() {
			_, _ = io.Copy(clientConn, destConn)
			_ = clientConn.Close()
		}()
	})
}

func startTLSConnectProxy(t *testing.T, proxyCert tls.Certificate, originAddr string, gotAuth *atomic.Value) string {
	t.Helper()
	srv := httptest.NewUnstartedServer(newConnectProxyHandler(originAddr, gotAuth))
	srv.TLS = &tls.Config{
		Certificates: []tls.Certificate{proxyCert},
		MinVersion:   tls.VersionTLS12,
	}
	srv.StartTLS()
	t.Cleanup(srv.Close)
	return srv.Listener.Addr().String()
}

func TestEffectiveProxyConfigResolvedAndStandalone(t *testing.T) {
	t.Run("ProxyResolved true ignores child environment NO_PROXY and proxy vars", func(t *testing.T) {
		t.Setenv("no_proxy", "")
		t.Setenv("NO_PROXY", "*")
		t.Setenv("http_proxy", "http://env-http:8080")
		t.Setenv("HTTP_PROXY", "http://env-http:8080")

		proxy := effectiveProxyConfig(Config{
			HTTPSProxy:    "http://proxy.local:8443",
			NoProxy:       "",
			ProxyResolved: true,
		})
		assert.Empty(t, proxy.HTTPProxy)
		assert.Equal(t, "http://proxy.local:8443", proxy.HTTPSProxy)
		assert.Empty(t, proxy.NoProxy)

		req := &http.Request{URL: mustParseURL(t, "https://mcr.microsoft.com")}
		got, err := proxyFunc(proxy)(req)
		require.NoError(t, err)
		require.NotNil(t, got, "child NO_PROXY=* must not bypass resolved proxy")
		assert.Equal(t, "proxy.local:8443", got.Host)
	})

	t.Run("ProxyResolved false inherits environment NO_PROXY for standalone runs", func(t *testing.T) {
		t.Setenv("no_proxy", "")
		t.Setenv("NO_PROXY", "*")

		proxy := effectiveProxyConfig(Config{
			HTTPSProxy:    "http://proxy.local:8443",
			NoProxy:       "",
			ProxyResolved: false,
		})
		assert.Equal(t, "*", proxy.NoProxy)

		req := &http.Request{URL: mustParseURL(t, "https://mcr.microsoft.com")}
		got, err := proxyFunc(proxy)(req)
		require.NoError(t, err)
		assert.Nil(t, got, "standalone run should inherit NO_PROXY=* and bypass proxy")
	})
}

func TestProxyFunc(t *testing.T) {
	pc := httpproxy.Config{
		HTTPProxy:  "http://user:pass@proxy.local:8080",
		HTTPSProxy: "http://user:secret@secproxy.local:8443",
		NoProxy:    "bypass.example.com",
	}

	t.Run("routes HTTPS through HTTPSProxy when not bypassed", func(t *testing.T) {
		req := &http.Request{URL: mustParseURL(t, "https://mcr.microsoft.com")}
		got, err := proxyFunc(pc)(req)
		require.NoError(t, err)
		require.NotNil(t, got)
		assert.Equal(t, "secproxy.local:8443", got.Host)
	})

	t.Run("bypasses when host matches NoProxy", func(t *testing.T) {
		req := &http.Request{URL: mustParseURL(t, "https://sub.bypass.example.com")}
		got, err := proxyFunc(pc)(req)
		require.NoError(t, err)
		assert.Nil(t, got)
	})

	t.Run("evaluates NO_PROXY on req.URL CDN alias host rather than req.Host", func(t *testing.T) {
		aliasBypass := httpproxy.Config{
			HTTPSProxy: "http://proxy.local:8443",
			NoProxy:    mcrCDNAliasHost,
		}
		req := &http.Request{
			URL:  mustParseURL(t, mcrCDNAliasURL),
			Host: mcrPublicHost,
		}
		got, err := proxyFunc(aliasBypass)(req)
		require.NoError(t, err)
		assert.Nil(t, got, "bypassing alias host should bypass proxy")

		mcrBypass := httpproxy.Config{
			HTTPSProxy: "http://proxy.local:8443",
			NoProxy:    mcrPublicHost,
		}
		got, err = proxyFunc(mcrBypass)(req)
		require.NoError(t, err)
		require.NotNil(t, got, "bypassing mcr.microsoft.com must NOT bypass alias host")
		assert.Equal(t, "proxy.local:8443", got.Host)
	})

	t.Run("invalid proxy URL returns sentinel error without leaking credentials", func(t *testing.T) {
		bad := httpproxy.Config{HTTPSProxy: "http://user:TOPSECRET@bad\x7fproxy:8080"}
		req := &http.Request{URL: mustParseURL(t, "https://mcr.microsoft.com")}
		_, err := proxyFunc(bad)(req)
		require.ErrorIs(t, err, errInvalidProxyURL)
		assert.NotContains(t, err.Error(), "TOPSECRET")
	})

	t.Run("NO_PROXY bypass wins over malformed proxy URL", func(t *testing.T) {
		badWithBypass := httpproxy.Config{
			HTTPSProxy: "http://user:TOPSECRET@bad\x7fproxy:8080",
			NoProxy:    "bypass.example.com",
		}
		bypassReq := &http.Request{URL: mustParseURL(t, "https://sub.bypass.example.com")}
		got, err := proxyFunc(badWithBypass)(bypassReq)
		require.NoError(t, err)
		assert.Nil(t, got, "host matching NO_PROXY must connect direct even when proxy URL is malformed")

		nonBypassReq := &http.Request{URL: mustParseURL(t, "https://mcr.microsoft.com")}
		_, err = proxyFunc(badWithBypass)(nonBypassReq)
		require.ErrorIs(t, err, errInvalidProxyURL)
		assert.NotContains(t, err.Error(), "TOPSECRET")
	})

	t.Run("HTTPS request does not fall back to HTTPProxy when HTTPSProxy is empty", func(t *testing.T) {
		httpOnly := httpproxy.Config{
			HTTPProxy: "http://proxy.local:8080",
		}
		httpsReq := &http.Request{URL: mustParseURL(t, "https://mcr.microsoft.com")}
		got, err := proxyFunc(httpOnly)(httpsReq)
		require.NoError(t, err)
		assert.Nil(t, got, "https:// must connect direct when HTTPSProxy is empty")

		httpReq := &http.Request{URL: mustParseURL(t, "http://mcr.microsoft.com")}
		got, err = proxyFunc(httpOnly)(httpReq)
		require.NoError(t, err)
		require.NotNil(t, got)
		assert.Equal(t, "proxy.local:8080", got.Host)
	})
}

func TestProbeAnyHTTPStatusAndMalformed302LocationReachable(t *testing.T) {
	for _, status := range []int{http.StatusOK, http.StatusForbidden, http.StatusNotFound, http.StatusServiceUnavailable} {
		t.Run(http.StatusText(status), func(t *testing.T) {
			var method atomic.Value
			srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				method.Store(r.Method)
				w.WriteHeader(status)
			}))
			defer srv.Close()

			pool := x509.NewCertPool()
			pool.AddCert(srv.Certificate())

			p := &prober{rootCAs: pool, probeTimeout: 2 * time.Second}
			res := p.run(t.Context(), endpointPlan{
				azEnvironment: "AZUREPUBLICCLOUD",
				urls:          []string{srv.URL},
			})

			assert.Equal(t, http.MethodHead, method.Load())
			assert.Equal(t, []string{srv.URL}, res.checked)
			assert.Empty(t, res.blocked)
		})
	}

	t.Run("302 with malformed Location is reachable", func(t *testing.T) {
		srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Location", "://bad")
			w.WriteHeader(http.StatusFound)
		}))
		defer srv.Close()

		pool := x509.NewCertPool()
		pool.AddCert(srv.Certificate())

		p := &prober{rootCAs: pool, probeTimeout: 2 * time.Second}
		res := p.run(t.Context(), endpointPlan{
			azEnvironment: "AZUREPUBLICCLOUD",
			urls:          []string{srv.URL},
		})

		assert.Equal(t, []string{srv.URL}, res.checked)
		assert.Empty(t, res.blocked)
	})
}

func TestProbeBlockedTimeoutAndRefused(t *testing.T) {
	t.Run("connection refused", func(t *testing.T) {
		ln, err := net.Listen("tcp", "127.0.0.1:0")
		require.NoError(t, err)
		addr := ln.Addr().String()
		require.NoError(t, ln.Close())

		p := &prober{probeTimeout: time.Second}
		res := p.run(t.Context(), endpointPlan{
			azEnvironment: "AZUREPUBLICCLOUD",
			urls:          []string{"https://" + addr},
		})
		require.Len(t, res.blocked, 1)
		assert.Equal(t, "https://"+addr+": connection_refused", res.blocked[0])
	})

	t.Run("timeout", func(t *testing.T) {
		ln, err := net.Listen("tcp", "127.0.0.1:0")
		require.NoError(t, err)
		defer func() { _ = ln.Close() }()
		// Accept but never respond to trigger timeout.
		go func() {
			conn, acceptErr := ln.Accept()
			if acceptErr == nil {
				time.Sleep(500 * time.Millisecond)
				_ = conn.Close()
			}
		}()

		p := &prober{probeTimeout: 100 * time.Millisecond}
		res := p.run(t.Context(), endpointPlan{
			azEnvironment: "AZUREPUBLICCLOUD",
			urls:          []string{"https://" + ln.Addr().String()},
		})
		require.Len(t, res.blocked, 1)
		assert.Equal(t, "https://"+ln.Addr().String()+": timeout", res.blocked[0])
	})
}

func TestProbeMCRCDNAliasHostSNIAndNoProxy(t *testing.T) {
	var gotHost, gotSNI string
	srv, pool := newCustomTLSServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotHost = r.Host
		if r.TLS != nil {
			gotSNI = r.TLS.ServerName
		}
		w.WriteHeader(http.StatusOK)
	}), mcrPublicHost)

	// Configure a broken proxy that is bypassed ONLY for mcrCDNAliasHost (not mcr.microsoft.com).
	// If NO_PROXY were evaluated on mcr.microsoft.com, this probe would hit the broken proxy and fail.
	p := &prober{
		rootCAs:      pool,
		probeTimeout: 2 * time.Second,
		dialContext:  newHostDialer(map[string]string{mcrCDNAliasHost: srv.Listener.Addr().String()}),
		proxy: httpproxy.Config{
			HTTPSProxy: "http://proxyuser:SUPERSECRET@127.0.0.1:1",
			NoProxy:    mcrCDNAliasHost,
		},
	}

	res := p.run(t.Context(), endpointPlan{
		azEnvironment: "AZUREPUBLICCLOUD",
		urls:          []string{mcrCDNAliasURL},
	})
	assert.Equal(t, []string{mcrCDNAliasURL}, res.checked)
	assert.Empty(t, res.blocked)
	assert.Equal(t, mcrPublicHost, gotHost)
	assert.Equal(t, mcrPublicHost, gotSNI)
}

func TestProbeMCRCDNAliasThroughHTTPSConnectProxy(t *testing.T) {
	const (
		proxySecretEscaped = "p%40ss!secret"
		proxySecretDecoded = "p@ss!secret"
	)
	expectedAuth := "Basic " + base64.StdEncoding.EncodeToString([]byte("alice:"+proxySecretDecoded))

	// Distinct certs: proxy cert is valid ONLY for 127.0.0.1; origin cert is valid ONLY for mcr.microsoft.com.
	proxyCert, _ := newCertForTargets(t, nil, []net.IP{net.ParseIP("127.0.0.1")})
	originCert, _ := newCertForTargets(t, []string{mcrPublicHost}, nil)
	wrongCert, _ := newCertForTargets(t, []string{"wrong.example.com"}, nil)

	proxyX509, err := x509.ParseCertificate(proxyCert.Certificate[0])
	require.NoError(t, err)
	originX509, err := x509.ParseCertificate(originCert.Certificate[0])
	require.NoError(t, err)

	combinedPool := x509.NewCertPool()
	combinedPool.AddCert(proxyX509)
	combinedPool.AddCert(originX509)

	t.Run("distinct valid proxy and origin certs succeed with decoded Basic auth", func(t *testing.T) {
		var gotHost, gotInnerSNI atomic.Value
		originSrv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			gotHost.Store(r.Host)
			if r.TLS != nil {
				gotInnerSNI.Store(r.TLS.ServerName)
			}
			w.WriteHeader(http.StatusOK)
		}))
		originSrv.TLS = &tls.Config{
			Certificates: []tls.Certificate{originCert},
			MinVersion:   tls.VersionTLS12,
		}
		originSrv.StartTLS()
		defer originSrv.Close()

		var gotAuth atomic.Value
		proxyAddr := startTLSConnectProxy(t, proxyCert, originSrv.Listener.Addr().String(), &gotAuth)

		p := &prober{
			rootCAs:      combinedPool,
			probeTimeout: 2 * time.Second,
			proxy: httpproxy.Config{
				HTTPSProxy: "https://alice:" + proxySecretEscaped + "@" + proxyAddr,
			},
		}

		res := p.run(t.Context(), endpointPlan{
			azEnvironment: "AZUREPUBLICCLOUD",
			urls:          []string{mcrCDNAliasURL},
		})
		assert.Equal(t, []string{mcrCDNAliasURL}, res.checked)
		assert.Empty(t, res.blocked)
		assert.Equal(t, expectedAuth, gotAuth.Load())
		assert.Equal(t, mcrPublicHost, gotHost.Load())
		assert.Equal(t, mcrPublicHost, gotInnerSNI.Load())
	})

	invalidCertCases := []struct {
		name          string
		proxyTLSCert  tls.Certificate
		originTLSCert tls.Certificate
	}{
		{
			name:          "rejects invalid proxy cert without leaking credentials",
			proxyTLSCert:  wrongCert,
			originTLSCert: originCert,
		},
		{
			name:          "rejects invalid origin cert without leaking credentials",
			proxyTLSCert:  proxyCert,
			originTLSCert: wrongCert,
		},
	}
	for _, tc := range invalidCertCases {
		t.Run(tc.name, func(t *testing.T) {
			originSrv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				w.WriteHeader(http.StatusOK)
			}))
			originSrv.TLS = &tls.Config{
				Certificates: []tls.Certificate{tc.originTLSCert},
				MinVersion:   tls.VersionTLS12,
			}
			originSrv.StartTLS()
			defer originSrv.Close()

			proxyAddr := startTLSConnectProxy(t, tc.proxyTLSCert, originSrv.Listener.Addr().String(), nil)

			p := &prober{
				rootCAs:      combinedPool,
				probeTimeout: 2 * time.Second,
				proxy: httpproxy.Config{
					HTTPSProxy: "https://alice:" + proxySecretEscaped + "@" + proxyAddr,
				},
			}

			res := p.run(t.Context(), endpointPlan{
				azEnvironment: "AZUREPUBLICCLOUD",
				urls:          []string{mcrCDNAliasURL},
			})
			require.Equal(t, []string{mcrCDNAliasURL + ": tls_error"}, res.blocked)
			assert.NotContains(t, res.blocked[0], proxySecretDecoded)
			assert.NotContains(t, res.blocked[0], proxySecretEscaped)
			assert.NotContains(t, res.blocked[0], "alice")
		})
	}

	t.Run("rejects oversized CONNECT response headers", func(t *testing.T) {
		ln, listenErr := tls.Listen("tcp", "127.0.0.1:0", &tls.Config{
			Certificates: []tls.Certificate{proxyCert},
			MinVersion:   tls.VersionTLS12,
		})
		require.NoError(t, listenErr)
		t.Cleanup(func() { _ = ln.Close() })

		go func() {
			conn, acceptErr := ln.Accept()
			if acceptErr != nil {
				return
			}
			defer func() { _ = conn.Close() }()
			tlsConn, ok := conn.(*tls.Conn)
			if !ok {
				return
			}
			if hsErr := tlsConn.Handshake(); hsErr != nil {
				return
			}
			br := bufio.NewReader(tlsConn)
			if _, readErr := http.ReadRequest(br); readErr != nil {
				return
			}
			_, _ = tlsConn.Write([]byte("HTTP/1.1 200 Connection Established\r\n"))
			// Write >64 KiB of headers without terminating the header block.
			headerLine := "X-Pad: " + strings.Repeat("a", 1024) + "\r\n"
			for range 80 {
				if _, wErr := tlsConn.Write([]byte(headerLine)); wErr != nil {
					return
				}
			}
			_, _ = tlsConn.Write([]byte("\r\n"))
		}()

		p := &prober{
			rootCAs:      combinedPool,
			probeTimeout: 2 * time.Second,
			proxy: httpproxy.Config{
				HTTPSProxy: "https://alice:" + proxySecretEscaped + "@" + ln.Addr().String(),
			},
		}

		res := p.run(t.Context(), endpointPlan{
			azEnvironment: "AZUREPUBLICCLOUD",
			urls:          []string{mcrCDNAliasURL},
		})
		require.Equal(t, []string{mcrCDNAliasURL + ": proxy_connect_error"}, res.blocked)
		assert.NotContains(t, res.blocked[0], proxySecretDecoded)
		assert.NotContains(t, res.blocked[0], proxySecretEscaped)
	})
}

func TestProbeMCRDataDiscoveryAndSASNonLeak(t *testing.T) {
	const sasSecret = "sig=TOP_SECRET_SAS_SIGNATURE_DO_NOT_LEAK"

	t.Run("valid 307 redirect discovers regional host and strips SAS", func(t *testing.T) {
		regionalHost := "westus2.data.mcr.microsoft.com"
		dataSrv, _ := newCustomTLSServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			assert.Equal(t, http.MethodHead, r.Method)
			w.WriteHeader(http.StatusForbidden)
		}), regionalHost)

		mcrSrv, _ := newCustomTLSServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			assert.Equal(t, http.MethodGet, r.Method)
			assert.Equal(t, mcrDataDiscoveryPath, r.URL.Path)
			w.Header().Set("Location", "https://"+strings.ToUpper(regionalHost)+"/blob/path?se=2099&"+sasSecret)
			w.WriteHeader(http.StatusTemporaryRedirect)
		}), mcrPublicHost)

		combined := x509.NewCertPool()
		combined.AddCert(dataSrv.Certificate())
		combined.AddCert(mcrSrv.Certificate())

		p := &prober{
			rootCAs:      combined,
			probeTimeout: 2 * time.Second,
			dialContext: newHostDialer(map[string]string{
				mcrPublicHost: mcrSrv.Listener.Addr().String(),
				regionalHost:  dataSrv.Listener.Addr().String(),
			}),
		}

		res := p.run(t.Context(), endpointPlan{
			azEnvironment: "AZUREPUBLICCLOUD",
			mcrBase:       mcrPublicHost,
			probeMCRData:  true,
		})

		assert.Equal(t, []string{"https://" + regionalHost}, res.checked)
		assert.Empty(t, res.blocked)
		assert.Empty(t, res.incomplete)
		for _, s := range append(append(res.checked, res.blocked...), res.incomplete...) {
			assert.NotContains(t, s, sasSecret)
			assert.NotContains(t, s, "?")
		}
	})

	t.Run("invalid/non-HTTPS/mismatched/oversized redirects go to Incomplete without leaking SAS", func(t *testing.T) {
		overlongLabel := strings.Repeat("a", 64)
		cases := []struct {
			name     string
			status   int
			location string
			want     string
		}{
			{
				name:     "non-3xx response",
				status:   http.StatusOK,
				location: "https://westus2.data.mcr.microsoft.com/blob?" + sasSecret,
				want:     "https://*.data.mcr.microsoft.com: HTTP 200 without https redirect",
			},
			{
				name:     "http instead of https redirect",
				status:   http.StatusTemporaryRedirect,
				location: "http://westus2.data.mcr.microsoft.com/blob?" + sasSecret,
				want:     "https://*.data.mcr.microsoft.com: HTTP 307 without https redirect",
			},
			{
				name:     "wrong domain",
				status:   http.StatusFound,
				location: "https://evil.example.com/blob?" + sasSecret,
				want:     "https://*.data.mcr.microsoft.com: unexpected redirect host",
			},
			{
				name:     "nested subdomain rejected",
				status:   http.StatusTemporaryRedirect,
				location: "https://a.b.data.mcr.microsoft.com/blob?" + sasSecret,
				want:     "https://*.data.mcr.microsoft.com: invalid redirect host",
			},
			{
				name:     "userinfo in redirect rejected",
				status:   http.StatusTemporaryRedirect,
				location: "https://user:pass@westus2.data.mcr.microsoft.com/blob?" + sasSecret,
				want:     "https://*.data.mcr.microsoft.com: invalid redirect host",
			},
			{
				name:     "64-byte DNS label rejected",
				status:   http.StatusTemporaryRedirect,
				location: "https://" + overlongLabel + ".data.mcr.microsoft.com/blob?" + sasSecret,
				want:     "https://*.data.mcr.microsoft.com: invalid redirect host",
			},
		}

		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				srv, pool := newCustomTLSServer(t, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
					if tc.location != "" {
						w.Header().Set("Location", tc.location)
					}
					w.WriteHeader(tc.status)
				}), mcrPublicHost)

				p := &prober{
					rootCAs:      pool,
					probeTimeout: 2 * time.Second,
					dialContext:  newHostDialer(map[string]string{mcrPublicHost: srv.Listener.Addr().String()}),
				}
				res := p.run(t.Context(), endpointPlan{
					azEnvironment: "AZUREPUBLICCLOUD",
					mcrBase:       mcrPublicHost,
					probeMCRData:  true,
				})
				assert.Empty(t, res.checked)
				assert.Empty(t, res.blocked)
				require.Equal(t, []string{tc.want}, res.incomplete)
				assert.NotContains(t, res.incomplete[0], sasSecret)
			})
		}
	})
}

func TestProbeThroughHTTPProxyAndCredentialNonLeak(t *testing.T) {
	const proxySecret = "PROXY_CREDENTIAL_NEVER_LEAK"

	t.Run("failed proxy never leaks proxy credentials", func(t *testing.T) {
		ln, err := net.Listen("tcp", "127.0.0.1:0")
		require.NoError(t, err)
		closedAddr := ln.Addr().String()
		require.NoError(t, ln.Close())

		p := &prober{
			probeTimeout: time.Second,
			proxy: httpproxy.Config{
				HTTPSProxy: "http://alice:" + proxySecret + "@" + closedAddr,
			},
		}
		res := p.run(t.Context(), endpointPlan{
			azEnvironment: "AZUREPUBLICCLOUD",
			mcrBase:       mcrPublicHost,
			urls:          []string{"https://management.azure.com"},
			probeMCRData:  true,
		})
		require.Len(t, res.blocked, 1)
		require.Len(t, res.incomplete, 1)
		assert.NotContains(t, res.blocked[0], proxySecret)
		assert.NotContains(t, res.blocked[0], "alice")
		assert.NotContains(t, res.incomplete[0], proxySecret)
		assert.NotContains(t, res.incomplete[0], "alice")
	})

	t.Run("non-200 HTTP proxy CONNECT reply is classified as proxy_connect_error without leaking body", func(t *testing.T) {
		const proxyBannerSecret = "secret-proxy-banner"
		proxySrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			assert.Equal(t, http.MethodConnect, r.Method)
			w.Header().Set("Proxy-Authenticate", `Basic realm="corp"`)
			w.WriteHeader(http.StatusProxyAuthRequired)
			_, _ = w.Write([]byte(proxyBannerSecret))
		}))
		defer proxySrv.Close()

		p := &prober{
			probeTimeout: 2 * time.Second,
			proxy: httpproxy.Config{
				HTTPSProxy: "http://alice:" + proxySecret + "@" + strings.TrimPrefix(proxySrv.URL, "http://"),
			},
		}
		res := p.run(t.Context(), endpointPlan{
			azEnvironment: "AZUREPUBLICCLOUD",
			urls:          []string{"https://target.example.com"},
		})
		require.Equal(t, []string{"https://target.example.com: proxy_connect_error"}, res.blocked)
		assert.NotContains(t, res.blocked[0], proxyBannerSecret)
		assert.NotContains(t, res.blocked[0], proxySecret)
		assert.NotContains(t, res.blocked[0], "alice")
	})

	t.Run("working CONNECT proxy routes probe cleanly", func(t *testing.T) {
		targetSrv, pool := newCustomTLSServer(t, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(http.StatusOK)
		}), "target.example.com")

		var gotAuth atomic.Value
		proxySrv := httptest.NewServer(newConnectProxyHandler(targetSrv.Listener.Addr().String(), &gotAuth))
		defer proxySrv.Close()

		p := &prober{
			rootCAs:      pool,
			probeTimeout: 2 * time.Second,
			proxy: httpproxy.Config{
				HTTPSProxy: "http://alice:" + proxySecret + "@" + strings.TrimPrefix(proxySrv.URL, "http://"),
			},
		}
		res := p.run(t.Context(), endpointPlan{
			azEnvironment: "AZUREPUBLICCLOUD",
			urls:          []string{"https://target.example.com"},
		})
		assert.NotEmpty(t, gotAuth.Load())
		assert.Equal(t, []string{"https://target.example.com"}, res.checked)
		assert.Empty(t, res.blocked)
	})
}

func TestExtractAndValidateMCRDataHost(t *testing.T) {
	host, reason := extractAndValidateMCRDataHost("HTTPS://westus2.data.mcr.microsoft.com/blob/path?sig=secret", mcrPublicHost, http.StatusTemporaryRedirect)
	assert.Empty(t, reason)
	assert.Equal(t, "westus2.data.mcr.microsoft.com", host)

	host, reason = extractAndValidateMCRDataHost("https://eastus2.data.mcr.microsoft.com:443/v2/oss/kubernetes/pause/blobs/sha256:abc?sig=secret", mcrPublicHost, http.StatusTemporaryRedirect)
	assert.Empty(t, reason)
	assert.Equal(t, "eastus2.data.mcr.microsoft.com", host)

	_, reason = extractAndValidateMCRDataHost("http://eastus2.data.mcr.microsoft.com/v2/blob", mcrPublicHost, http.StatusFound)
	assert.Equal(t, "HTTP 302 without https redirect", reason)

	_, reason = extractAndValidateMCRDataHost("https://eastus2.data.mcr.microsoft.com:8443/v2/blob", mcrPublicHost, http.StatusTemporaryRedirect)
	assert.Equal(t, "invalid redirect host", reason)

	_, reason = extractAndValidateMCRDataHost("https://user@eastus2.data.mcr.microsoft.com/v2/blob", mcrPublicHost, http.StatusTemporaryRedirect)
	assert.Equal(t, "invalid redirect host", reason)

	_, reason = extractAndValidateMCRDataHost("https://user@eastus2.data.mcr.microsoft.com:443/v2/blob", mcrPublicHost, http.StatusTemporaryRedirect)
	assert.Equal(t, "invalid redirect host", reason)

	maxLabel := strings.Repeat("a", 63)
	host, reason = extractAndValidateMCRDataHost("https://"+maxLabel+".data.mcr.microsoft.com/blob", mcrPublicHost, http.StatusTemporaryRedirect)
	assert.Empty(t, reason)
	assert.Equal(t, maxLabel+".data.mcr.microsoft.com", host)

	overlongLabel := strings.Repeat("a", 64)
	_, reason = extractAndValidateMCRDataHost("https://"+overlongLabel+".data.mcr.microsoft.com/blob", mcrPublicHost, http.StatusTemporaryRedirect)
	assert.Equal(t, "invalid redirect host", reason)
}

func TestClassifyProbeErrorDNS(t *testing.T) {
	assert.Equal(t, "dns_timeout", classifyProbeError(&net.DNSError{Err: "i/o timeout", Name: "mcr.microsoft.com", IsTimeout: true, UnwrapErr: context.DeadlineExceeded}))
	assert.Equal(t, "dns_error", classifyProbeError(&net.DNSError{Err: "no such host", Name: "mcr.microsoft.com", IsTimeout: false}))
	assert.Equal(t, "canceled", classifyProbeError(&net.DNSError{Err: "operation was canceled", Name: "mcr.microsoft.com", UnwrapErr: context.Canceled}))
}

func TestClassifyProbeErrorEOF(t *testing.T) {
	assert.Equal(t, "connection_closed", classifyProbeError(io.EOF))
	assert.Equal(t, "connection_closed", classifyProbeError(io.ErrUnexpectedEOF))
}

func TestClassifyProbeErrorTLSAlert(t *testing.T) {
	assert.Equal(t, "tls_error", classifyProbeError(tls.AlertError(40)))
}

func TestURLDialAddr(t *testing.T) {
	cases := []struct {
		raw  string
		want string
	}{
		{"https://[::1]", "[::1]:443"},
		{"https://[::1]:8443", "[::1]:8443"},
		{"https://proxy.example.com", "proxy.example.com:443"},
		{"https://proxy.example.com:8443", "proxy.example.com:8443"},
	}
	for _, tc := range cases {
		t.Run(tc.raw, func(t *testing.T) {
			assert.Equal(t, tc.want, urlDialAddr(mustParseURL(t, tc.raw)))
		})
	}
}

func mustParseURL(t *testing.T, raw string) *url.URL {
	t.Helper()
	u, err := url.Parse(raw)
	require.NoError(t, err)
	return u
}
