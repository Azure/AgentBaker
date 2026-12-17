package main

import (
	"context"
	"encoding/pem"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"strconv"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

func TestCloudCertificateRequestRetryAndCancellation(t *testing.T) {
	for _, tc := range []struct {
		name      string
		status    int
		body      string
		failures  int32
		wantWaits []time.Duration
	}{
		{"transient", http.StatusServiceUnavailable, "do-not-log-body", 2, []time.Duration{3 * time.Second, 3 * time.Second}},
		{"rate limited", http.StatusForbidden, "RequestRateLimitExceeded", 2, []time.Duration{3 * time.Second, 6 * time.Second}},
		{"exhausted", http.StatusServiceUnavailable, "do-not-log-body", cloudRequestAttempts, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := newTestCloudInitializer(t, cloudTestUbuntu)
			var attempts atomic.Int32
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				if attempts.Add(1) <= tc.failures {
					w.WriteHeader(tc.status)
					_, _ = io.WriteString(w, tc.body)
					return
				}
				_, _ = io.WriteString(w, "success")
			}))
			defer server.Close()
			c.wireEndpoint = server.URL
			var waits []time.Duration
			c.wait = func(_ context.Context, delay time.Duration) error {
				waits = append(waits, delay)
				return nil
			}
			body, err := c.requestCertificates(t.Context(), "/test")
			if tc.failures == cloudRequestAttempts {
				require.Error(t, err)
				require.NotContains(t, err.Error(), tc.body)
				require.EqualValues(t, cloudRequestAttempts, attempts.Load())
				require.Len(t, waits, cloudRequestAttempts-1)
			} else {
				require.NoError(t, err)
				require.Equal(t, "success", string(body))
				require.Equal(t, tc.wantWaits, waits)
			}
		})
	}
	t.Run("cancellation during backoff", func(t *testing.T) {
		c := newTestCloudInitializer(t, cloudTestUbuntu)
		var attempts atomic.Int32
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			attempts.Add(1)
			w.WriteHeader(http.StatusServiceUnavailable)
		}))
		defer server.Close()
		c.wireEndpoint = server.URL
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		c.wait = func(ctx context.Context, _ time.Duration) error {
			cancel()
			return ctx.Err()
		}
		_, err := c.requestCertificates(ctx, "/test")
		require.ErrorIs(t, err, context.Canceled)
		require.EqualValues(t, 1, attempts.Load())
	})
}

func TestCloudCertificateTruncatedHTTP200(t *testing.T) {
	complete := cloudTestCertificate(t)
	for _, tc := range []struct {
		name     string
		failures int32
	}{
		{"recover on retry", 1},
		{"exhaust retries", cloudRequestAttempts},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := newTestCloudInitializer(t, cloudTestUbuntu)
			var attempts atomic.Int32
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				attempt := attempts.Add(1)
				w.Header().Set("Content-Length", strconv.Itoa(len(complete)))
				w.WriteHeader(http.StatusOK)
				if attempt <= tc.failures {
					// Returning fewer bytes than Content-Length closes the response early.
					_, _ = w.Write(complete[:len(complete)/2])
					return
				}
				_, _ = w.Write(complete)
			}))
			defer server.Close()
			c.wireEndpoint = server.URL
			waits := 0
			c.wait = func(ctx context.Context, _ time.Duration) error {
				waits++
				return ctx.Err()
			}

			body, err := c.requestCertificates(t.Context(), certificatePackagePath("root", "crt"))
			wantAttempts := tc.failures + 1
			if tc.failures == cloudRequestAttempts {
				wantAttempts = cloudRequestAttempts
				require.ErrorIs(t, err, io.ErrUnexpectedEOF)
				require.Nil(t, body)
			} else {
				require.NoError(t, err)
				require.Equal(t, complete, body)
			}
			require.Equal(t, wantAttempts, attempts.Load())
			require.EqualValues(t, wantAttempts-1, waits)
		})
	}
}

func TestCloudOperationCertificateTruncatedDownload(t *testing.T) {
	complete := cloudTestCertificate(t)
	for _, failures := range []int32{1, cloudRequestAttempts} {
		t.Run(strconv.Itoa(int(failures)), func(t *testing.T) {
			c := newTestCloudInitializer(t, cloudTestUbuntu)
			var attempts atomic.Int32
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch r.RequestURI {
				case "/machine?comp=acmspackage&type=operationrequestsroot&ext=json":
					_, _ = io.WriteString(w, `{"OperationsInfo":[{"ResouceFileName":"truncated.crt"},{"ResouceFileName":"complete.crt"}]}`)
				case "/machine?comp=acmspackage&type=truncated&ext=crt":
					attempt := attempts.Add(1)
					w.Header().Set("Content-Length", strconv.Itoa(len(complete)))
					w.WriteHeader(http.StatusOK)
					if attempt <= failures {
						_, _ = w.Write(complete[:len(complete)/2])
						return
					}
					_, _ = w.Write(complete)
				case "/machine?comp=acmspackage&type=complete&ext=crt":
					_, _ = w.Write(complete)
				default:
					t.Errorf("unexpected certificate request: %s", r.RequestURI)
					w.WriteHeader(http.StatusNotFound)
				}
			}))
			defer server.Close()
			c.wireEndpoint = server.URL

			certificates, err := c.operationCertificateGroup(t.Context(), "operationrequestsroot")
			require.NoError(t, err)
			want := map[string][]byte{"complete.crt": complete}
			wantAttempts := failures + 1
			if failures == cloudRequestAttempts {
				wantAttempts = cloudRequestAttempts
				_, statErr := os.Stat(c.path("/root/AzureCACertificates/truncated.crt"))
				require.ErrorIs(t, statErr, os.ErrNotExist)
			} else {
				want["truncated.crt"] = complete
			}
			require.Equal(t, wantAttempts, attempts.Load())
			require.Equal(t, want, certificates)
			for name, payload := range want {
				cached, readErr := os.ReadFile(c.path("/root/AzureCACertificates/" + name))
				require.NoError(t, readErr)
				require.Equal(t, payload, cached)
			}
		})
	}
}

func TestCloudCertificateCloseDelimitedResponse(t *testing.T) {
	complete := cloudTestCertificate(t)
	partial := complete[:len(complete)/2]
	c := newTestCloudInitializer(t, cloudTestUbuntu)
	var attempts atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		attempts.Add(1)
		hijacker, ok := w.(http.Hijacker)
		if !ok {
			t.Error("test server does not support connection hijacking")
			return
		}
		conn, writer, err := hijacker.Hijack()
		if err != nil {
			t.Errorf("hijack test connection: %v", err)
			return
		}
		defer conn.Close()
		if _, err := writer.WriteString("HTTP/1.1 200 OK\r\nConnection: close\r\n\r\n" + string(partial)); err != nil {
			t.Errorf("write close-delimited response: %v", err)
			return
		}
		if err := writer.Flush(); err != nil {
			t.Errorf("flush close-delimited response: %v", err)
		}
	}))
	defer server.Close()
	c.wireEndpoint = server.URL

	body, err := c.requestCertificates(t.Context(), certificatePackagePath("root", "crt"))
	require.NoError(t, err)
	require.Equal(t, partial, body)
	require.EqualValues(t, 1, attempts.Load())
}

func TestCloudCertificateRequestsDoNotFollowRedirects(t *testing.T) {
	c := newTestCloudInitializer(t, cloudTestUbuntu)
	var redirected atomic.Int32
	target := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { redirected.Add(1) }))
	defer target.Close()
	source := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, target.URL, http.StatusFound)
	}))
	defer source.Close()
	c.wireEndpoint = source.URL
	_, err := c.requestCertificates(t.Context(), "/test")
	require.ErrorContains(t, err, "HTTP 302")
	require.Zero(t, redirected.Load())
}

func TestCloudCertificateNamesAndPublicContent(t *testing.T) {
	for _, name := range []string{"", ".", "..", "../root.crt", "/root.crt", "root\x00.crt"} {
		require.False(t, validCloudCertificateName(name), name)
	}
	for _, name := range []string{"root+ca.crt", `..\root.crt`, "root\n.crt"} {
		require.True(t, validCloudCertificateName(name), name)
	}
	cert := cloudTestCertificate(t)
	private := pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: []byte("not-a-real-private-key")})
	got, err := publicCloudCertificates(append(private, cert...))
	require.NoError(t, err)
	require.Equal(t, cert, got)
	for _, bad := range [][]byte{nil, private, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: []byte("invalid")})} {
		_, err = publicCloudCertificates(bad)
		require.Error(t, err)
	}
}

func TestCloudLegacyCertificateTransport(t *testing.T) {
	c := newTestCloudInitializer(t, cloudTestUbuntu)
	c.run = func(*exec.Cmd) error {
		t.Fatal("certificate retrieval must not invoke trust-store tools")
		return nil
	}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		query := r.URL.Query()
		if r.URL.Path != "/machine" || query.Get("comp") != "acmspackage" ||
			query.Get("type") != "cacertificates" || query.Get("ext") != "json" {
			t.Errorf("unexpected legacy certificate request: %s", r.URL)
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		_, _ = io.WriteString(w, `{"Certificates":[{"Name":"root.cer","CertBody":"first\r\nsecond\r\n"},{"Name":"../escape.cer","CertBody":"ignored"}]}`)
	}))
	defer server.Close()
	c.wireEndpoint = server.URL
	certificates, err := c.legacyCertificates(t.Context())
	require.NoError(t, err)
	payload := []byte("first\nsecond\r\n")
	require.Equal(t, map[string][]byte{"root.crt": payload}, certificates)
	cached, err := os.ReadFile(c.path("/root/AzureCACertificates/root.crt"))
	require.NoError(t, err)
	require.Equal(t, payload, cached)
	_, err = os.Stat(c.path("/root/escape.crt"))
	require.ErrorIs(t, err, os.ErrNotExist)
}

func TestCloudOperationCertificateTransport(t *testing.T) {
	c := newTestCloudInitializer(t, "ID=azurelinux\n")
	c.run = func(*exec.Cmd) error {
		t.Fatal("certificate retrieval must not invoke trust-store tools")
		return nil
	}
	serveCloudOperationTestResponses(t, c,
		[]string{"missing.crt", "empty.crt", "root+ca.crt", "unfiltered.cer"},
		[]string{"intermediate.crt"})
	certificates, err := c.operationCertificates(t.Context())
	require.NoError(t, err)
	payload := []byte("certificate payload\n")
	require.Equal(t, map[string][]byte{
		"root+ca.crt":      payload,
		"unfiltered.cer":   payload,
		"intermediate.crt": payload,
	}, certificates)
	for name, want := range certificates {
		cached, readErr := os.ReadFile(c.path("/root/AzureCACertificates/" + name))
		require.NoError(t, readErr)
		require.Equal(t, want, cached)
	}
	_, err = os.Stat(c.path("/etc/pki/ca-trust/source/anchors"))
	require.ErrorIs(t, err, os.ErrNotExist)
}

func TestCloudCertificateTransportPreservesShellQuery(t *testing.T) {
	for _, tc := range []struct {
		name           string
		filename       string
		wantRequestURI string
	}{
		{
			name:           "ordinary resource",
			filename:       "root.crt",
			wantRequestURI: "/machine?comp=acmspackage&type=root&ext=crt",
		},
		{
			name:           "literal plus",
			filename:       "root+ca.crt",
			wantRequestURI: "/machine?comp=acmspackage&type=root+ca&ext=crt",
		},
		{
			name:           "percent-escaped plus",
			filename:       "root%2Bca.crt",
			wantRequestURI: "/machine?comp=acmspackage&type=root%2Bca&ext=crt",
		},
		{
			name:           "ampersand",
			filename:       "root&ca.crt",
			wantRequestURI: "/machine?comp=acmspackage&type=root&ca&ext=crt",
		},
		{
			name:           "plus in extension",
			filename:       "root.crt+ca",
			wantRequestURI: "/machine?comp=acmspackage&type=root&ext=crt+ca",
		},
		{
			name:           "percent escape in extension",
			filename:       "root.c%2Brt",
			wantRequestURI: "/machine?comp=acmspackage&type=root&ext=c%2Brt",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := newTestCloudInitializer(t, cloudTestUbuntu)
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.RequestURI != tc.wantRequestURI {
					t.Errorf("certificate request differs from init-aks-cloud.sh: got %q, want %q", r.RequestURI, tc.wantRequestURI)
				}
				_, _ = io.WriteString(w, "raw certificate payload\n\n")
			}))
			defer server.Close()
			c.wireEndpoint = server.URL
			payload, err := c.operationCertificate(t.Context(), tc.filename)
			require.NoError(t, err)
			require.Equal(t, "raw certificate payload\n", string(payload))
		})
	}
}

func TestCloudOperationCertificateGroupJSON(t *testing.T) {
	payloads := map[string][]byte{
		"root.crt":   cloudTestCertificate(t),
		"second.crt": cloudTestCertificate(t),
	}
	testCases := []struct {
		name      string
		response  string
		wantNames []string
		wantErr   string
	}{
		{
			name:      "one space after colon",
			response:  `{"OperationsInfo":[{"ResouceFileName": "root.crt"}]}`,
			wantNames: []string{"root.crt"},
		},
		{
			name:      "compact JSON",
			response:  `{"OperationsInfo":[{"ResouceFileName":"root.crt"}]}`,
			wantNames: []string{"root.crt"},
		},
		{
			name: "indented JSON",
			response: `{
  "OperationsInfo": [
    {
      "ResouceFileName": "root.crt"
    }
  ]
}`,
			wantNames: []string{"root.crt"},
		},
		{
			name:      "tabs CRLF and whitespace around colon",
			response:  "\r\n{\r\n\t\"OperationsInfo\"\t:\t[\r\n\t{\"ResouceFileName\"\r\n:\t \"root.crt\"}\r\n]\r\n}\t\r\n",
			wantNames: []string{"root.crt"},
		},
		{
			name:      "JSON escaped filename",
			response:  `{"OperationsInfo":[{"ResouceFileName":"\u0072oot.crt"}]}`,
			wantNames: []string{"root.crt"},
		},
		{
			name: "ignore filenames at other levels",
			response: `{
  "ResouceFileName": "wrong.crt",
  "Metadata": {"ResouceFileName": "nested.crt"},
  "OperationsInfo": [
    {"ResouceFileName": "root.crt", "Metadata": {"ResouceFileName": "nested-entry.crt"}}
  ]
}`,
			wantNames: []string{"root.crt"},
		},
		{
			name: "skip non-string and missing names",
			response: `{"OperationsInfo":[
  {"ResouceFileName":42},
  {"ResouceFileName":null},
  {"OtherField":"ignored"},
  {"ResouceFileName":"root.crt"}
]}`,
			wantNames: []string{"root.crt"},
		},
		{
			name:      "multiple resources",
			response:  `{"OperationsInfo":[{"ResouceFileName":"root.crt"},{"ResouceFileName":"second.crt"}]}`,
			wantNames: []string{"root.crt", "second.crt"},
		},
		{
			name:     "truncated JSON containing a filename",
			response: `{"OperationsInfo":[{"ResouceFileName": "root.crt"}]`,
			wantErr:  "decode Azure cloud",
		},
		{
			name:     "filename only at the wrong level",
			response: `{"ResouceFileName": "root.crt"}`,
			wantErr:  "contains no certificate filenames",
		},
		{
			name:     "top-level array",
			response: `[{"ResouceFileName": "root.crt"}]`,
			wantErr:  "decode Azure cloud",
		},
		{
			name:     "OperationsInfo is not an array",
			response: `{"OperationsInfo":{"ResouceFileName": "root.crt"}}`,
			wantErr:  "decode Azure cloud",
		},
		{
			name:     "corrected spelling is not the protocol field",
			response: `{"OperationsInfo":[{"ResourceFileName": "root.crt"}]}`,
			wantErr:  "contains no certificate filenames",
		},
		{
			name:     "null OperationsInfo",
			response: `{"OperationsInfo":null}`,
			wantErr:  "contains no certificate filenames",
		},
		{
			name:     "empty OperationsInfo",
			response: `{"OperationsInfo":[]}`,
			wantErr:  "contains no certificate filenames",
		},
		{
			name:     "no string filenames",
			response: `{"OperationsInfo":[{"ResouceFileName":42},{"ResouceFileName":null}]}`,
			wantErr:  "contains no certificate filenames",
		},
	}
	for _, kind := range []string{"operationrequestsroot", "operationrequestsintermediate"} {
		for _, tc := range testCases {
			t.Run(kind+"/"+tc.name, func(t *testing.T) {
				c := newTestCloudInitializer(t, cloudTestUbuntu)
				manifestURI := "/machine?comp=acmspackage&type=" + kind + "&ext=json"
				var manifests, downloads atomic.Int32
				server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					switch r.Method + " " + r.RequestURI {
					case http.MethodGet + " " + manifestURI:
						manifests.Add(1)
						w.Header().Set("Content-Type", "application/json")
						_, _ = io.WriteString(w, tc.response)
					case http.MethodGet + " /machine?comp=acmspackage&type=root&ext=crt":
						downloads.Add(1)
						_, _ = w.Write(payloads["root.crt"])
					case http.MethodGet + " /machine?comp=acmspackage&type=second&ext=crt":
						downloads.Add(1)
						_, _ = w.Write(payloads["second.crt"])
					default:
						t.Errorf("unexpected certificate request: %s %s", r.Method, r.RequestURI)
						w.WriteHeader(http.StatusNotFound)
					}
				}))
				defer server.Close()
				c.wireEndpoint = server.URL

				certificates, err := c.operationCertificateGroup(t.Context(), kind)
				require.EqualValues(t, 1, manifests.Load())
				require.EqualValues(t, len(tc.wantNames), downloads.Load())
				if tc.wantErr != "" {
					require.ErrorContains(t, err, tc.wantErr)
					require.Nil(t, certificates)
					_, statErr := os.Stat(c.path("/root/AzureCACertificates"))
					require.ErrorIs(t, statErr, os.ErrNotExist)
					return
				}
				require.NoError(t, err)
				want := make(map[string][]byte, len(tc.wantNames))
				for _, name := range tc.wantNames {
					want[name] = payloads[name]
					cached, readErr := os.ReadFile(c.path("/root/AzureCACertificates/" + name))
					require.NoError(t, readErr)
					require.Equal(t, payloads[name], cached)
				}
				require.Equal(t, want, certificates)
				cached, readErr := os.ReadDir(c.path("/root/AzureCACertificates"))
				require.NoError(t, readErr)
				require.Len(t, cached, len(tc.wantNames))
			})
		}
	}
}
