package scenario

import (
	"net/http"
	"testing"
	"testing/synctest"

	"github.com/Azure/agentbaker/e2e/config"
	"github.com/Azure/agentbaker/e2e/logging"
	"github.com/Azure/azure-sdk-for-go/sdk/azcore/arm"
	"github.com/Azure/azure-sdk-for-go/sdk/azcore/fake"
	"github.com/Azure/azure-sdk-for-go/sdk/azcore/policy"
	"github.com/Azure/azure-sdk-for-go/sdk/azcore/to"
	"github.com/Azure/azure-sdk-for-go/sdk/resourcemanager/containerservice/armcontainerservice/v8"
	"github.com/stretchr/testify/require"
)

func TestCreateClusterWaitsForAnotherRunnersOperation(t *testing.T) {
	for _, operation := range []string{"create", "update"} {
		t.Run(operation, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				// Body returned by AKS on 2026-12-13 to concurrent GPU E2E runners.
				conflict := `{"error":{"code":"OperationNotAllowed","message":"Operation is not allowed because there's an in-progress ` +
					operation + ` managed cluster operation (operation ID: 4efab9a6-e082-44b0-8cbb-5fb2808d7172) on the managed cluster started on UTC 2026-12-13T09:07:22Z. Please wait for it to finish before starting a new operation, or check status with 'az aks operation show ...'. You may also use 'az aks operation-abort ...' to abort the ongoing operation.","subcode":"AnotherOperationInProgress"}}`
				puts := 0
				aks, err := armcontainerservice.NewManagedClustersClient("test", &fake.TokenCredential{}, &arm.ClientOptions{
					ClientOptions: policy.ClientOptions{
						Retry: policy.RetryOptions{MaxRetries: -1},
						PerCallPolicies: []policy.Policy{vmssCreationTestPolicy(func(req *http.Request) *http.Response {
							if req.Method == http.MethodPut {
								puts++
								return gcResponse(req, http.StatusConflict, conflict)
							}
							require.Equal(t, http.MethodGet, req.Method)
							return gcResponse(req, http.StatusOK, `{"name":"abe2e-kubenet-v5-b0c12","properties":{"provisioningState":"Succeeded"}}`)
						})},
					},
				})
				require.NoError(t, err)
				previousAzure := config.Azure
				t.Cleanup(func() { config.Azure = previousAzure })
				config.Azure = &config.AzureClient{AKS: aks}

				cluster, err := createNewAKSClusterWithRetry(logging.WithLogger(t.Context(), t), &armcontainerservice.ManagedCluster{
					Name:     to.Ptr("abe2e-kubenet-v5-b0c12"),
					Location: to.Ptr("westus3"),
				})
				require.NoError(t, err)
				require.Equal(t, "abe2e-kubenet-v5-b0c12", *cluster.Name)
				require.Equal(t, 1, puts, "must wait for the other operation instead of sending more PUTs")
			})
		})
	}
}
