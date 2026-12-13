package scenario

import (
	"fmt"
	"testing"

	"github.com/Azure/azure-sdk-for-go/sdk/azcore"
	"github.com/stretchr/testify/require"
)

func TestIsRetryableClusterError(t *testing.T) {
	// A failed create operation is returned by the operation GET with status 200.
	vnetBusy := fmt.Errorf("failed to wait for aks cluster creation %w",
		&azcore.ResponseError{StatusCode: 200, ErrorCode: "VirtualNetworkNotInSucceededState"})
	require.True(t, isRetryableClusterError(vnetBusy))

	require.False(t, isRetryableClusterError(&azcore.ResponseError{StatusCode: 200, ErrorCode: "InvalidParameter"}))
}
