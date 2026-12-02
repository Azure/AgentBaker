package config

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/Azure/agentbaker/e2e/logging"
	"github.com/Azure/azure-sdk-for-go/sdk/azcore"
	"github.com/Azure/azure-sdk-for-go/sdk/azcore/arm"
	"github.com/Azure/azure-sdk-for-go/sdk/azcore/policy"
	"github.com/Azure/azure-sdk-for-go/sdk/azcore/to"
	"github.com/Azure/azure-sdk-for-go/sdk/resourcemanager/compute/armcompute/v8"
	"github.com/stretchr/testify/require"
)

type galleryTestPolicy func(*http.Request) (int, string)

func (f galleryTestPolicy) Do(req *policy.Request) (*http.Response, error) {
	status, body := f(req.Raw())
	return &http.Response{
		StatusCode: status,
		Header:     http.Header{"Content-Type": {"application/json"}},
		Body:       io.NopCloser(strings.NewReader(body)),
		Request:    req.Raw(),
	}, nil
}

func galleryTestClient(respond galleryTestPolicy) *AzureClient {
	return &AzureClient{ArmOptions: &arm.ClientOptions{
		ClientOptions: policy.ClientOptions{PerCallPolicies: []policy.Policy{respond}},
	}}
}

func galleryTestVersion(state, replicationState string) string {
	return `{
		"id": "/subscriptions/test/resourceGroups/rg/providers/Microsoft.Compute/galleries/gallery/images/image/versions/1.0.0",
		"name": "1.0.0",
		"location": "westus",
		"properties": {
			"provisioningState": "` + state + `",
			"publishingProfile": {"targetRegions": [{"name": "eastus"}]},
			"replicationStatus": {"summary": [{"region": "eastus", "state": "` + replicationState + `"}]}
		}
	}`
}

func TestMetadataImageReplicatesExactBuildVersion(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx := logging.WithLogger(t.Context(), discardLogger{})
		const resourceID = "/subscriptions/test/resourceGroups/rg/providers/Microsoft.Compute/galleries/gallery/images/image/versions/1.0.0"
		metadata := map[string]vhdMetadataEntry{
			"IMAGE": {ResourceID: resourceID, Version: "untrusted", Regions: []string{"westus"}},
		}
		originalAzure := Azure
		t.Cleanup(func() { Azure = originalAzure })
		updated := false
		Azure = galleryTestClient(func(req *http.Request) (int, string) {
			require.Equal(t, resourceID, req.URL.Path)
			if req.Method == http.MethodPatch {
				var update armcompute.GalleryImageVersionUpdate
				require.NoError(t, json.NewDecoder(req.Body).Decode(&update))
				var regions []string
				for _, region := range update.Properties.PublishingProfile.TargetRegions {
					regions = append(regions, *region.Name)
				}
				require.ElementsMatch(t, []string{"westus", "eastus"}, regions)
				require.False(t, *update.Properties.SafetyProfile.AllowDeletionOfReplicatedLocations)
				updated = true
			} else {
				require.Equal(t, http.MethodGet, req.Method)
			}
			if updated {
				return http.StatusOK, galleryTestVersion("Succeeded", "Completed")
			}
			return http.StatusOK, strings.ReplaceAll(galleryTestVersion("Succeeded", "Completed"), "eastus", "westus")
		})
		image := Image{Name: "image", Gallery: &Gallery{SubscriptionID: "wrong", Name: "wrong"}, Version: ""}
		vhd, err := getVHDResourceIDFromMetadata(ctx, metadata, image, "eastus")
		require.NoError(t, err)
		require.Equal(t, VHDResourceID(resourceID), vhd)
		require.True(t, updated)
		require.Equal(t, "wrong", image.Gallery.Name)
		require.Empty(t, image.Version)
	})
}

func TestMetadataImageSelectionDoesNotFallBack(t *testing.T) {
	const resourceID = "/subscriptions/test/resourceGroups/rg/providers/Microsoft.Compute/galleries/gallery/images/image/versions/1.0.0"
	for _, tt := range []struct {
		name        string
		entry       vhdMetadataEntry
		imageName   string
		status      int
		wantErr     string
		wantMissing bool
	}{
		{name: "already replicated", entry: vhdMetadataEntry{ResourceID: resourceID, Regions: []string{"EASTUS"}}, imageName: "image"},
		{name: "missing image", entry: vhdMetadataEntry{ResourceID: resourceID, Regions: []string{"westus"}}, imageName: "missing", wantErr: "not present", wantMissing: true},
		{name: "invalid ID", entry: vhdMetadataEntry{ResourceID: "invalid", Regions: []string{"westus"}}, imageName: "image", wantErr: "resource ID"},
		{name: "wrong definition", entry: vhdMetadataEntry{ResourceID: VHDResourceID(strings.ReplaceAll(resourceID, "/image/", "/other/")), Regions: []string{"westus"}}, imageName: "image", wantErr: "not a gallery version"},
		{name: "replication forbidden", entry: vhdMetadataEntry{ResourceID: resourceID, Regions: []string{"westus"}}, imageName: "image", status: http.StatusForbidden, wantErr: "403"},
		{name: "build image deleted", entry: vhdMetadataEntry{ResourceID: resourceID, Regions: []string{"westus"}}, imageName: "image", status: http.StatusNotFound, wantErr: "404"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			originalAzure := Azure
			t.Cleanup(func() { Azure = originalAzure })
			Azure = galleryTestClient(func(req *http.Request) (int, string) {
				require.NotZero(t, tt.status, "ready or invalid metadata must not call Azure")
				require.Equal(t, http.MethodGet, req.Method)
				require.Equal(t, resourceID, req.URL.Path)
				return tt.status, `{"error":{"code":"TestFailure","message":"cannot read build image"}}`
			})
			vhd, err := getVHDResourceIDFromMetadata(logging.WithLogger(t.Context(), discardLogger{}),
				map[string]vhdMetadataEntry{"image": tt.entry}, Image{Name: tt.imageName}, "eastus")
			if tt.wantErr == "" {
				require.NoError(t, err)
				require.Equal(t, VHDResourceID(resourceID), vhd)
			} else {
				require.ErrorContains(t, err, tt.wantErr)
				require.Empty(t, vhd)
				if tt.wantMissing {
					require.ErrorIs(t, err, ErrNotFound)
				} else {
					require.NotErrorIs(t, err, ErrNotFound, "replication failures must fail, not skip, a scenario")
				}
			}
		})
	}
}

func TestEnsureReplicationChecksRegionalReadiness(t *testing.T) {
	for _, tt := range []struct {
		name            string
		provisioning    string
		replication     string
		cancelAfterRead bool
		errorContains   string
	}{
		{name: "completed", provisioning: "Succeeded", replication: "Completed"},
		{name: "advertised but still replicating", provisioning: "Succeeded", replication: "InProgress", cancelAfterRead: true, errorContains: "context canceled"},
		{name: "unknown regional state", provisioning: "Succeeded", replication: "Unknown", cancelAfterRead: true, errorContains: "context canceled"},
		{name: "regional replication failed", provisioning: "Succeeded", replication: "Failed", errorContains: "replication failed in eastus"},
		{name: "aggregate and regional failure", provisioning: "Failed", replication: "Failed", errorContains: "replication failed in eastus"},
		{name: "version failed", provisioning: "Failed", replication: "Completed", errorContains: "operation failed with state: Failed"},
		{name: "another region updating", provisioning: "Updating", replication: "Completed", cancelAfterRead: true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			ctx, cancel := context.WithCancel(logging.WithLogger(t.Context(), discardLogger{}))
			defer cancel()
			client := galleryTestClient(func(req *http.Request) (int, string) {
				require.Equal(t, http.MethodGet, req.Method)
				require.Equal(t, "ReplicationStatus", req.URL.Query().Get("$expand"))
				if tt.cancelAfterRead {
					cancel()
				}
				return http.StatusOK, galleryTestVersion(tt.provisioning, tt.replication)
			})
			image := &Image{Name: "image", Gallery: &Gallery{SubscriptionID: "test", ResourceGroupName: "rg", Name: "gallery"}}
			var snapshot armcompute.GalleryImageVersion
			require.NoError(t, json.Unmarshal([]byte(galleryTestVersion(tt.provisioning, "Unknown")), &snapshot))
			err := client.ensureReplication(ctx, image, &snapshot, "eastus")
			if tt.errorContains != "" {
				require.ErrorContains(t, err, tt.errorContains)
			} else {
				require.NoError(t, err)
			}
		})
	}
}

func TestEnsureReplicationPreservesLiveRegions(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx := logging.WithLogger(t.Context(), discardLogger{})
		image := &Image{Name: "image", Gallery: &Gallery{SubscriptionID: "test", ResourceGroupName: "rg", Name: "gallery"}}
		var snapshot armcompute.GalleryImageVersion
		require.NoError(t, json.Unmarshal([]byte(strings.ReplaceAll(galleryTestVersion("Succeeded", "Completed"), "eastus", "westus")), &snapshot))
		current := strings.Replace(galleryTestVersion("Succeeded", "Completed"),
			`[{"name": "eastus"}]`, `[{"name": "westus"}, {"name": "northeurope"}]`, 1)
		updated := false
		readAfterUpdate := false
		client := galleryTestClient(func(req *http.Request) (int, string) {
			if req.Method == http.MethodPatch {
				var update armcompute.GalleryImageVersionUpdate
				require.NoError(t, json.NewDecoder(req.Body).Decode(&update))
				var regions []string
				for _, region := range update.Properties.PublishingProfile.TargetRegions {
					regions = append(regions, *region.Name)
				}
				require.ElementsMatch(t, []string{"westus", "northeurope", "eastus"}, regions)
				require.NotNil(t, update.Properties.SafetyProfile)
				require.NotNil(t, update.Properties.SafetyProfile.AllowDeletionOfReplicatedLocations)
				require.False(t, *update.Properties.SafetyProfile.AllowDeletionOfReplicatedLocations)
				require.False(t, updated)
				updated = true
				current = strings.Replace(current, `{"name": "northeurope"}`, `{"name": "northeurope"}, {"name": "eastus"}`, 1)
			} else {
				require.Equal(t, http.MethodGet, req.Method)
				readAfterUpdate = updated
			}
			return http.StatusOK, current
		})
		require.NoError(t, client.ensureReplication(ctx, image, &snapshot, "eastus"))
		require.True(t, updated)
		require.True(t, readAfterUpdate)
	})
}

func TestEnsureReplicationReconcilesRejectedUpdates(t *testing.T) {
	for _, tt := range []struct {
		name    string
		status  int
		rejects int
		regions []string
		stalled bool
	}{
		{name: "stale targets", status: http.StatusBadRequest, rejects: 2, regions: []string{"northeurope", "westeurope"}},
		{name: "operation conflict", status: http.StatusConflict, rejects: 1, regions: []string{"northeurope"}},
		{name: "another writer adds requested region", status: http.StatusConflict, rejects: 1, regions: []string{"eastus"}},
		{name: "conflict without new targets", status: http.StatusConflict, rejects: 1},
		{name: "persistent invalid request", status: http.StatusBadRequest, rejects: -1},
		{name: "persistent conflict", status: http.StatusConflict, rejects: -1},
		{name: "authentication failed", status: http.StatusUnauthorized, rejects: -1},
		{name: "permission denied", status: http.StatusForbidden, rejects: -1},
		{name: "deadline preserves update error", status: http.StatusConflict, rejects: 1, regions: []string{"northeurope"}, stalled: true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				ctx, cancel := context.WithTimeout(logging.WithLogger(t.Context(), discardLogger{}), 3*time.Minute)
				defer cancel()
				image := &Image{Name: "image", Gallery: &Gallery{SubscriptionID: "test", ResourceGroupName: "rg", Name: "gallery"}}
				var live armcompute.GalleryImageVersion
				require.NoError(t, json.Unmarshal([]byte(galleryTestVersion("Succeeded", "Completed")), &live))
				live.Properties.PublishingProfile.TargetRegions[0].Name = to.Ptr("westus")
				snapshot := live
				writes, reads := 0, 0
				client := galleryTestClient(func(req *http.Request) (int, string) {
					if req.Method == http.MethodPatch {
						writes++
						var update armcompute.GalleryImageVersionUpdate
						require.NoError(t, json.NewDecoder(req.Body).Decode(&update))
						require.Nil(t, update.Tags)
						require.Nil(t, update.Properties.StorageProfile)
						require.False(t, *update.Properties.SafetyProfile.AllowDeletionOfReplicatedLocations)
						var targets []string
						for _, region := range update.Properties.PublishingProfile.TargetRegions {
							targets = append(targets, *region.Name)
						}
						expected := []string{"eastus"}
						for _, region := range live.Properties.PublishingProfile.TargetRegions {
							expected = append(expected, *region.Name)
						}
						require.ElementsMatch(t, expected, targets)
						if tt.rejects < 0 || writes <= tt.rejects {
							if writes <= len(tt.regions) {
								live.Properties.PublishingProfile.TargetRegions = append(live.Properties.PublishingProfile.TargetRegions, &armcompute.TargetRegion{Name: to.Ptr(tt.regions[writes-1])})
								live.Properties.ProvisioningState = to.Ptr(armcompute.GalleryProvisioningStateUpdating)
							}
							return tt.status, `{"error":{"code":"TestRejectedUpdate","message":"update rejected"}}`
						}
						live.Properties.PublishingProfile = update.Properties.PublishingProfile
					} else {
						require.Equal(t, http.MethodGet, req.Method)
						require.Equal(t, "ReplicationStatus", req.URL.Query().Get("$expand"))
						reads++
					}
					body, err := json.Marshal(live)
					require.NoError(t, err)
					if !tt.stalled {
						live.Properties.ProvisioningState = to.Ptr(armcompute.GalleryProvisioningStateSucceeded)
					}
					return http.StatusOK, string(body)
				})
				err := client.ensureReplication(ctx, image, &snapshot, "eastus")
				if tt.rejects < 0 || tt.stalled {
					var responseErr *azcore.ResponseError
					require.ErrorAs(t, err, &responseErr)
					require.Equal(t, tt.status, responseErr.StatusCode)
					require.Equal(t, "TestRejectedUpdate", responseErr.ErrorCode)
					if tt.status == http.StatusUnauthorized || tt.status == http.StatusForbidden {
						require.NotErrorIs(t, err, context.DeadlineExceeded)
						require.Equal(t, 1, writes)
						require.Equal(t, 1, reads)
					} else {
						require.ErrorIs(t, err, context.DeadlineExceeded)
						if tt.stalled {
							require.Equal(t, 1, writes)
						} else {
							require.Greater(t, writes, 1)
						}
					}
				} else {
					require.NoError(t, err)
					require.True(t, targetsRegion(&snapshot, "eastus"))
					for _, region := range tt.regions {
						require.True(t, targetsRegion(&snapshot, region))
					}
					expectedWrites := tt.rejects + 1
					if len(tt.regions) > 0 && tt.regions[0] == "eastus" {
						expectedWrites = 1
					}
					require.Equal(t, expectedWrites, writes)
				}
				require.GreaterOrEqual(t, reads, writes)
			})
		})
	}
}

func TestEnsureSIGImageVersionReportsRegionalFailure(t *testing.T) {
	ctx := logging.WithLogger(t.Context(), discardLogger{})
	client := galleryTestClient(func(req *http.Request) (int, string) {
		require.Equal(t, http.MethodGet, req.Method)
		return http.StatusOK, strings.Replace(galleryTestVersion("Failed", "Failed"),
			`"state": "Failed"`, `"state": "Failed", "details": "regional storage quota exceeded"`, 1)
	})
	image := &Image{Name: "image", Version: "1.0.0", Gallery: &Gallery{SubscriptionID: "test", ResourceGroupName: "rg", Name: "gallery"}}
	_, err := client.EnsureSIGImageVersion(ctx, image, "eastus")
	require.ErrorContains(t, err, "replication failed in eastus: regional storage quota exceeded")
}

func TestEnsureReplicationUsesCallerDeadlineAndPollInterval(t *testing.T) {
	for _, provisioning := range []string{"Succeeded", "Updating"} {
		for _, outcome := range []string{"deadline", "completed"} {
			t.Run(provisioning+"/"+outcome, func(t *testing.T) {
				previousInterval := Config.DefaultPollInterval
				Config.DefaultPollInterval = 37 * time.Second
				defer func() { Config.DefaultPollInterval = previousInterval }()
				synctest.Test(t, func(t *testing.T) {
					ctx, cancel := context.WithTimeout(logging.WithLogger(t.Context(), discardLogger{}), 12*time.Minute)
					defer cancel()
					start := time.Now()
					var reads []time.Duration
					client := galleryTestClient(func(req *http.Request) (int, string) {
						require.Equal(t, http.MethodGet, req.Method)
						reads = append(reads, time.Since(start))
						regionalState := "InProgress"
						if outcome == "completed" && time.Since(start) >= 11*time.Minute {
							regionalState = "Completed"
						}
						return http.StatusOK, galleryTestVersion(provisioning, regionalState)
					})
					image := &Image{Name: "image", Gallery: &Gallery{SubscriptionID: "test", ResourceGroupName: "rg", Name: "gallery"}}
					var snapshot armcompute.GalleryImageVersion
					require.NoError(t, json.Unmarshal([]byte(galleryTestVersion(provisioning, "InProgress")), &snapshot))
					err := client.ensureReplication(ctx, image, &snapshot, "eastus")
					if outcome == "completed" {
						require.NoError(t, err)
						require.GreaterOrEqual(t, time.Since(start), 11*time.Minute)
					} else {
						require.ErrorIs(t, err, context.DeadlineExceeded)
						require.Equal(t, 12*time.Minute, time.Since(start))
					}
					require.Greater(t, len(reads), 2)
					for i := 1; i < len(reads); i++ {
						if reads[i] != reads[i-1] {
							require.Equal(t, Config.DefaultPollInterval, reads[i]-reads[i-1])
						}
					}
				})
			})
		}
	}
}
