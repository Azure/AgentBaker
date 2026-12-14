package config

import (
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/Azure/azure-sdk-for-go/sdk/azcore/arm"
	"github.com/Azure/azure-sdk-for-go/sdk/azcore/policy"
	"github.com/Azure/azure-sdk-for-go/sdk/resourcemanager/authorization/armauthorization/v3"
	"github.com/stretchr/testify/require"
)

type roleTestPolicy func(*http.Request) *http.Response

func (f roleTestPolicy) Do(req *policy.Request) (*http.Response, error) {
	return f(req.Raw()), nil
}

func TestAssignRoleRetriesConcurrentUpdateConflict(t *testing.T) {
	puts := 0
	responder := roleTestPolicy(func(req *http.Request) *http.Response {
		require.Equal(t, http.MethodPut, req.Method)
		puts++
		status, body := http.StatusConflict, `{"error":{"code":"RoleAssignmentUpdateConflict","message":"conflict"}}`
		if puts > 1 {
			status, body = http.StatusCreated, `{"name":"a","properties":{}}`
		}
		return &http.Response{StatusCode: status, Header: http.Header{"Content-Type": {"application/json"}},
			Body: io.NopCloser(strings.NewReader(body)), Request: req}
	})
	opts := &arm.ClientOptions{ClientOptions: policy.ClientOptions{PerCallPolicies: []policy.Policy{responder}}}
	client, err := armauthorization.NewRoleAssignmentsClient("test", nil, opts)
	require.NoError(t, err)

	a := &AzureClient{RoleAssignments: client}
	require.NoError(t, a.assignRole(t.Context(), "/subscriptions/test", "principal", "role"))
	require.Equal(t, 2, puts)
}
