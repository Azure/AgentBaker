package scenario

import (
	"net/http"
	"os"
	"path/filepath"
	"testing"

	"github.com/Azure/agentbaker/e2e/config"
	"github.com/Azure/azure-sdk-for-go/sdk/azcore/arm"
	"github.com/Azure/azure-sdk-for-go/sdk/azcore/policy"
	"github.com/Azure/azure-sdk-for-go/sdk/resourcemanager/containerregistry/armcontainerregistry/v2"
	"github.com/stretchr/testify/require"
	"k8s.io/client-go/rest"
	"k8s.io/client-go/rest/fake"
)

func TestPrivateACRPullSecretPreservesLocalKubeconfig(t *testing.T) {
	respond := vmssCreationTestPolicy(func(req *http.Request) *http.Response {
		require.Equal(t, "listCredentials", filepath.Base(req.URL.Path))
		return gcResponse(req, http.StatusOK, `{"username":"test","passwords":[{"value":"test"}]}`)
	})
	registries, err := armcontainerregistry.NewRegistriesClient("test", nil, &arm.ClientOptions{
		ClientOptions: policy.ClientOptions{PerCallPolicies: []policy.Policy{respond}},
	})
	require.NoError(t, err)
	original := config.Azure
	t.Cleanup(func() { config.Azure = original })
	config.Azure = &config.AzureClient{RegistriesClient: registries}

	home := t.TempDir()
	t.Setenv("HOME", home)
	path := filepath.Join(home, ".kube", "config")
	cluster := nodeConfigTestCluster("1.36.5").Model
	for _, existing := range []bool{false, true} {
		if existing {
			require.NoError(t, os.MkdirAll(filepath.Dir(path), 0700))
			require.NoError(t, os.WriteFile(path, []byte("original"), 0600))
		}
		created := false
		client := fake.CreateHTTPClient(func(req *http.Request) (*http.Response, error) {
			require.Equal(t, http.MethodPost, req.Method)
			require.Equal(t, "/api/v1/namespaces/default/secrets", req.URL.Path)
			created = true
			return gcResponse(req, http.StatusCreated, `{"kind":"Secret","apiVersion":"v1"}`), nil
		})
		kube := &Kubeclient{RESTConfig: &rest.Config{Host: "https://cluster.test", Transport: client.Transport}}
		require.NoError(t, createPrivateAzureContainerRegistryPullSecret(t.Context(), cluster, kube, "rg", true))
		require.True(t, created)
		content, err := os.ReadFile(path)
		if existing {
			require.NoError(t, err)
			require.Equal(t, "original", string(content))
		} else {
			require.ErrorIs(t, err, os.ErrNotExist)
		}
	}
}
