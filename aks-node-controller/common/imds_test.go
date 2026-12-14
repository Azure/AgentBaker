package common

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestGetIMDSJSON(t *testing.T) {
	t.Run("sends Metadata header and decodes 200 JSON", func(t *testing.T) {
		var gotHeader string
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			gotHeader = r.Header.Get("Metadata")
			_, _ = w.Write([]byte(`{"azEnvironment":"AzurePublicCloud","resourceId":"/subscriptions/sub/vm"}`))
		}))
		defer srv.Close()

		var doc struct {
			AzEnvironment string `json:"azEnvironment"`
			ResourceID    string `json:"resourceId"`
		}
		require.NoError(t, GetIMDSJSON(t.Context(), srv.URL, 64*1024, &doc))
		assert.Equal(t, "true", gotHeader)
		assert.Equal(t, "AzurePublicCloud", doc.AzEnvironment)
		assert.Equal(t, "/subscriptions/sub/vm", doc.ResourceID)
	})

	t.Run("ignores HTTP_PROXY for proxy-eligible non-loopback hosts", func(t *testing.T) {
		var proxyHits atomic.Int32
		proxySrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			proxyHits.Add(1)
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(`{"azEnvironment":"ProxyCloud"}`))
		}))
		defer proxySrv.Close()

		t.Setenv("HTTP_PROXY", proxySrv.URL)
		t.Setenv("http_proxy", proxySrv.URL)
		t.Setenv("NO_PROXY", "")
		t.Setenv("no_proxy", "")

		var doc map[string]any
		err := GetIMDSJSON(t.Context(), "http://imds.invalid/metadata/instance/compute", 64*1024, &doc)
		require.Error(t, err)
		assert.Equal(t, int32(0), proxyHits.Load(), "IMDS requests must never use HTTP_PROXY")
	})

	t.Run("returns error on non-200 HTTP status", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(http.StatusServiceUnavailable)
		}))
		defer srv.Close()

		var out map[string]any
		err := GetIMDSJSON(t.Context(), srv.URL, 64*1024, &out)
		require.Error(t, err)
		assert.Contains(t, err.Error(), "503")
	})

	t.Run("respects maxBodyBytes cap and fails JSON decode on truncated body", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			_, _ = w.Write([]byte(`{"payload":"` + strings.Repeat("x", 128) + `"}`))
		}))
		defer srv.Close()

		var out struct {
			Payload string `json:"payload"`
		}
		err := GetIMDSJSON(t.Context(), srv.URL, 32, &out)
		require.Error(t, err)
		assert.Empty(t, out.Payload)
	})
}
