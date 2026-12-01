package scenario

import (
	"testing"

	"github.com/Azure/agentbaker/e2e/components"
	"github.com/Azure/agentbaker/pkg/agent/datamodel"
	"github.com/Masterminds/semver/v3"
	"github.com/stretchr/testify/require"
)

func TestWindowsPISKubernetesVersions(t *testing.T) {
	for _, tc := range []struct {
		name           string
		versions       []string
		clusterVersion string
		base, custom   string
		errorContains  string
	}{
		{
			name:           "newest same-minor patches use semantic ordering",
			versions:       []string{"v1.35.9", "v1.35.10", "1.35.10", "v1.35.11-rc.1", "invalid"},
			clusterVersion: "1.35.8", base: "1.35.9", custom: "1.35.10",
		},
		{
			name:           "same-minor pair preferred over newer adjacent pair",
			versions:       []string{"v1.34.10", "v1.34.11", "v1.35.8"},
			clusterVersion: "1.35.8", base: "1.34.10", custom: "1.34.11",
		},
		{
			name:           "adjacent cached minors exclude kubelets newer than the control plane",
			versions:       []string{"v1.33.13", "v1.34.11", "v1.35.8", "v1.36.4"},
			clusterVersion: "v1.35.5", base: "1.34.11", custom: "1.35.8",
		},
		{
			name:     "duplicates do not form a version pair",
			versions: []string{"v1.35.8", "1.35.8", "1.35.8+build.2"}, clusterVersion: "1.35.8",
			errorContains: "two distinct Windows Kubernetes versions",
		},
		{
			name:     "rejects kubelets more than three minors behind",
			versions: []string{"v1.32.12", "v1.33.13"}, clusterVersion: "1.36.4",
			errorContains: "two distinct Windows Kubernetes versions",
		},
		{
			name:     "rejects versions unsupported on Windows 2025",
			versions: []string{"v1.31.14", "v1.32.12"}, clusterVersion: "1.33.13",
			errorContains: "two distinct Windows Kubernetes versions",
		},
		{
			name:     "rejects non-adjacent minors",
			versions: []string{"v1.32.12", "v1.34.11"}, clusterVersion: "1.34.11",
			errorContains: "two distinct Windows Kubernetes versions",
		},
		{
			name: "empty metadata", clusterVersion: "1.35.8",
			errorContains: "two distinct Windows Kubernetes versions",
		},
		{
			name: "invalid cluster version", clusterVersion: "invalid",
			errorContains: "parse Windows PIS cluster Kubernetes version",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			containerd := []string{"v2.0.14-azure.1"}
			versions, err := selectWindowsPISVersions(tc.versions, containerd, containerd, tc.clusterVersion, datamodel.AKSWindows2025Gen2)
			if tc.errorContains != "" {
				require.ErrorContains(t, err, tc.errorContains)
				return
			}
			require.NoError(t, err)
			require.Equal(t, tc.base, versions.baseKubernetes)
			require.Equal(t, tc.custom, versions.customKubernetes)
		})
	}
}

func TestWindowsPISVersionsFromComponents(t *testing.T) {
	kubernetes := components.GetExpectedPackageVersions("kubernetes-binaries", "windows", "default")
	ws2022 := components.GetExpectedPackageVersions("containerd", "windows", "ws2022")
	ws2025 := components.GetExpectedPackageVersions("containerd", "windows", "ws2025")
	for _, versions := range [][]string{kubernetes, ws2022, ws2025} {
		for i := range versions {
			versions[i] = components.RemoveLeadingV(versions[i])
		}
	}
	for _, distro := range []datamodel.Distro{datamodel.AKSWindows2022Containerd, datamodel.AKSWindows2025Gen2} {
		t.Run(string(distro), func(t *testing.T) {
			var controlPlane *semver.Version
			for _, raw := range kubernetes {
				v, err := semver.StrictNewVersion(raw)
				require.NoError(t, err)
				if windowsKubernetesVersionSupported(distro, v) && (controlPlane == nil || v.GreaterThan(controlPlane)) {
					controlPlane = v
				}
			}
			require.NotNil(t, controlPlane, "components.json must list supported Windows Kubernetes releases")
			versions, err := selectWindowsPISVersions(kubernetes, ws2022, ws2025, controlPlane.String(), distro)
			require.NoError(t, err)
			require.Contains(t, kubernetes, versions.baseKubernetes)
			require.Contains(t, kubernetes, versions.customKubernetes)
			require.Contains(t, ws2022, versions.containerd)
			require.Contains(t, ws2025, versions.containerd)
			t.Logf("Selected from components.json: %+v", versions)
		})
	}
}

func TestWindowsPISVersionsRespectOSSupport(t *testing.T) {
	for _, tc := range []struct {
		distro datamodel.Distro
		base   string
		custom string
	}{
		{datamodel.AKSWindows2022Containerd, "1.35.8", "1.36.4"},
		{datamodel.AKSWindows2022ContainerdGen2, "1.35.8", "1.36.4"},
		{datamodel.AKSWindows2025Gen2, "1.36.4", "1.37.0"},
	} {
		t.Run(string(tc.distro), func(t *testing.T) {
			kubernetes := []string{"v1.35.8", "v1.36.4", "v1.37.0"}
			containerd := []string{"v2.0.4-azure.1"}
			versions, err := selectWindowsPISVersions(kubernetes, containerd, containerd, "1.37.0", tc.distro)
			require.NoError(t, err)
			require.Equal(t, tc.base, versions.baseKubernetes)
			require.Equal(t, tc.custom, versions.customKubernetes)
		})
	}
}

func TestWindowsPISContainerdVersion(t *testing.T) {
	for _, tc := range []struct {
		name   string
		ws2022 []string
		ws2025 []string
		want   string
	}{
		{
			name:   "highest common supported version",
			ws2022: []string{"v1.7.36-azure.1", "v2.0.9-azure.1", "v2.0.14-azure.1", "v2.3.7-azure.1"},
			ws2025: []string{"2.0.14-azure.1", "v2.0.9-azure.1"}, want: "2.0.14-azure.1",
		},
		{
			name:   "new release line follows metadata and excludes release candidates",
			ws2022: []string{"v2.0.14-azure.1", "v2.3.7-azure.2", "v2.3.7-azure.10", "v2.4.0-rc.1", "v3.0.0-azure.1"},
			ws2025: []string{"v2.0.14-azure.1", "v2.3.7-azure.2", "v2.3.7-azure.10", "v2.4.0-rc.1", "v3.0.0-azure.1"}, want: "2.3.7-azure.10",
		},
		{
			name:   "no common package",
			ws2022: []string{"v2.0.14-azure.1"}, ws2025: []string{"v2.3.7-azure.1"},
		},
		{
			name:   "containerd 1.x is unsupported for the shared Windows 2025 test",
			ws2022: []string{"v1.7.36-azure.1"}, ws2025: []string{"v1.7.36-azure.1"},
		},
		{name: "empty metadata"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			versions, err := selectWindowsPISVersions([]string{"v1.35.8", "v1.34.11"}, tc.ws2022, tc.ws2025, "1.35.8", datamodel.AKSWindows2025Gen2)
			if tc.want == "" {
				require.ErrorContains(t, err, "containerd 2.x combined package shared by Windows ws2022 and ws2025")
				return
			}
			require.NoError(t, err)
			require.Equal(t, tc.want, versions.containerd)
		})
	}
}
