package imds

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestGetCompute(t *testing.T) {
	const body = `{"resourceId":"/subscriptions/sub/resourceGroups/rg/providers/Microsoft.Compute/virtualMachines/vm","azEnvironment":"AzureCloud","name":"vm"}`
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		assert.Equal(t, "true", r.Header.Get("Metadata"))
		assert.Equal(t, "/instance/compute", r.URL.Path)
		assert.Equal(t, "json", r.URL.Query().Get("format"))
		assert.NotEmpty(t, r.URL.Query().Get("api-version"))
		_, _ = w.Write([]byte(body))
	}))
	defer server.Close()

	client := Client{BaseURL: server.URL}
	compute, err := client.GetCompute(t.Context())
	require.NoError(t, err)
	assert.Equal(t, "/subscriptions/sub/resourceGroups/rg/providers/Microsoft.Compute/virtualMachines/vm", compute.ResourceID)
	assert.Equal(t, "AzureCloud", compute.AzEnvironment)
}

func TestGetComputeResponseLimit(t *testing.T) {
	const body = `{"resourceId":"vm"}`
	for _, size := range []int{1 << 20, 1<<20 + 1} {
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path == "/instance/compute" {
				http.Redirect(w, r, "/redirected", http.StatusFound)
				return
			}
			_, _ = w.Write([]byte(strings.Repeat(" ", size-len(body)) + body))
		}))
		compute, err := Client{BaseURL: server.URL}.GetCompute(t.Context())
		server.Close()
		if size > 1<<20 {
			require.Error(t, err)
		} else {
			require.NoError(t, err)
			assert.Equal(t, "vm", compute.ResourceID)
		}
	}
}

func TestGetAttestedSignature(t *testing.T) {
	for _, tc := range []struct {
		status          int
		body, wantError string
	}{
		{http.StatusOK, `{"signature":"signature-data"}`, ""},
		{http.StatusOK, `{}`, "empty signature"},
		{http.StatusOK, `not json`, "invalid character"},
		{http.StatusInternalServerError, ``, "500"},
	} {
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			assert.Equal(t, "/attested/document", r.URL.Path)
			assert.Equal(t, "true", r.Header.Get("Metadata"))
			w.WriteHeader(tc.status)
			_, _ = w.Write([]byte(tc.body))
		}))
		client := Client{BaseURL: server.URL}
		signature, err := client.GetAttestedSignature(t.Context())
		server.Close()
		if tc.wantError != "" {
			require.ErrorContains(t, err, tc.wantError)
		} else {
			require.NoError(t, err)
			assert.Equal(t, "signature-data", signature)
		}
	}
}
