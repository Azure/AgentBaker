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
	t.Run("200 JSON with Metadata header", func(t *testing.T) {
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

	t.Run("bypasses HTTP_PROXY for non-loopback host", func(t *testing.T) {
		var hits atomic.Int32
		proxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			hits.Add(1)
			_, _ = w.Write([]byte(`{"azEnvironment":"ProxyCloud"}`))
		}))
		defer proxy.Close()
		t.Setenv("HTTP_PROXY", proxy.URL)
		t.Setenv("http_proxy", proxy.URL)
		t.Setenv("NO_PROXY", "")
		t.Setenv("no_proxy", "")
		var doc map[string]any
		require.Error(t, GetIMDSJSON(t.Context(), "http://imds.invalid/metadata/instance/compute", 64*1024, &doc))
		assert.Zero(t, hits.Load())
	})

	t.Run("non-200 status and maxBodyBytes truncation", func(t *testing.T) {
		srv503 := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(503) }))
		defer srv503.Close()
		var out map[string]any
		require.ErrorContains(t, GetIMDSJSON(t.Context(), srv503.URL, 64*1024, &out), "503")

		srvBig := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			_, _ = w.Write([]byte(`{"payload":"` + strings.Repeat("x", 128) + `"}`))
		}))
		defer srvBig.Close()
		require.Error(t, GetIMDSJSON(t.Context(), srvBig.URL, 32, &out))
	})
}
