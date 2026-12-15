package scenario

import (
	"context"
	"crypto/sha256"
	"fmt"
	"os"
	"time"

	"github.com/Azure/agentbaker/e2e/components"
	"github.com/Azure/agentbaker/e2e/config"
	"github.com/Azure/agentbaker/e2e/logging"
	"github.com/Azure/agentbaker/pkg/agent/datamodel"
	"k8s.io/apimachinery/pkg/util/wait"
)

func init() {
	for _, tc := range []struct {
		name        string
		vhd         *config.Image
		windows2025 bool
	}{
		{"Windows2022Gen2_AzureNetwork_Reboot", config.VHDWindows2022ContainerdGen2, false},
		{"Windows2025Gen2_AzureNetwork_Reboot", config.VHDWindows2025Gen2, true},
	} {
		Register(&Scenario{
			Name:        tc.name,
			Description: "Reboot a single-stack Azure CNI node, verify the branch IPv4 readiness guard ran, and check fresh pod egress before and after reboot",
			Config: Config{
				Cluster:               ClusterAzureNetwork,
				VHD:                   tc.vhd,
				SkipDefaultValidation: true,
				WaitForSSHAfterReboot: 10 * time.Minute,
				BootstrapConfigMutatorWithError: func(ctx context.Context, _ *Cluster, nbc *datamodel.NodeBootstrappingConfiguration) error {
					cseURL, err := CachedBranchCSEPackageURL(ctx, branchCSEZipRequest{Location: config.Config.DefaultLocation})
					if err != nil {
						return fmt.Errorf("prepare branch CSE for reboot scenario: %w", err)
					}
					nbc.ContainerService.Properties.WindowsProfile.CseScriptsPackageURL = cseURL
					if tc.windows2025 {
						return Windows2025BootstrapConfigMutator(nbc)
					}
					return nil
				},
				Validator: validateWindowsNetworkAfterReboot,
			},
		})
	}
}

func validateWindowsNetworkAfterReboot(ctx context.Context, s *Scenario) error {
	if err := ValidateCommonWindows(ctx, s); err != nil {
		return fmt.Errorf("validate Windows provisioning before reboot: %w", err)
	}
	if err := ValidateNodeCanRunAPod(ctx, s); err != nil {
		return fmt.Errorf("validate workloads before reboot: %w", err)
	}
	source, err := os.ReadFile(repoPath("staging/cse/windows/provisioningscripts/windowsnodereset.ps1"))
	if err != nil {
		return fmt.Errorf("read branch node-reset script: %w", err)
	}
	precheck := fmt.Sprintf(`$ErrorActionPreference = 'Stop'
if ((Get-FileHash 'C:\k\windowsnodereset.ps1' -Algorithm SHA256).Hash -ne '%x') {
    throw 'Installed node-reset script does not match the branch'
}
$task = Get-ScheduledTask -TaskName 'k8s-restart-job'
if (-not ($task.Actions.Arguments -match 'windowsnodereset.ps1') -or $task.State -eq 'Disabled') {
    throw 'Node-reset startup task is not enabled with the expected script'
}
if ((Get-Service kubelet).Status -ne 'Running') { throw 'Kubelet is not running before reboot' }
`, sha256.Sum256(source))
	if _, err := execScriptOnVMForScenarioValidateExitCode(ctx, s, precheck, 0, "validate branch script and startup task before reboot"); err != nil {
		return err
	}
	if err := validateWindowsPodEgress(ctx, s); err != nil {
		return fmt.Errorf("validate pod egress before reboot: %w", err)
	}
	if err := RebootVMAndWaitForSSH(ctx, s); err != nil {
		return err
	}
	var lastErr error
	if err := wait.PollUntilContextTimeout(ctx, 10*time.Second, 5*time.Minute, true, func(ctx context.Context) (bool, error) {
		_, lastErr = execScriptOnVMForScenarioValidateExitCode(ctx, s, validateWindowsRebootGuardScript, 0, "wait for current-boot node reset and IPv4 readiness")
		if lastErr != nil {
			logging.Logf(ctx, "waiting for Windows reboot guard: %s", lastErr)
		}
		return lastErr == nil, nil
	}); err != nil {
		return fmt.Errorf("wait for Windows reboot guard: %w; last check: %s", err, lastErr)
	}
	if _, err := s.Runtime.Kube.WaitUntilNodeReady(ctx, s.Runtime.VM.KubeName); err != nil {
		return fmt.Errorf("wait for node readiness after reboot: %w", err)
	}
	if err := ValidateNodeCanRunAPod(ctx, s); err != nil {
		return fmt.Errorf("validate fresh workloads after reboot: %w", err)
	}
	if err := validateWindowsPodEgress(ctx, s); err != nil {
		return fmt.Errorf("validate fresh pod egress after reboot: %w", err)
	}
	return nil
}

const validateWindowsRebootGuardScript = `$ErrorActionPreference = 'Stop'
$bootTime = (Get-CimInstance Win32_OperatingSystem).LastBootUpTime.ToUniversalTime()
$task = Get-ScheduledTask -TaskName 'k8s-restart-job'
$taskInfo = Get-ScheduledTaskInfo -TaskName 'k8s-restart-job'
if ($task.State -eq 'Running' -or $taskInfo.LastRunTime.ToUniversalTime() -lt $bootTime -or $taskInfo.LastTaskResult -ne 0) {
    throw 'Node-reset startup task has not completed successfully in this boot'
}
$bootLog = @(Get-Content 'C:\k\windowsnodereset.log' | Where-Object {
    $_ -match '^(?<Time>\S+): ' -and [DateTimeOffset]::Parse($Matches.Time).UtcDateTime -ge $bootTime
})
if (-not ($bootLog -match 'Node IPv4 address .* is Preferred\.')) {
    throw 'No successful IPv4 readiness check in this boot'
}
if (-not ($bootLog -match 'Exiting windowsnodereset\.ps1')) {
    throw 'Node-reset script did not finish in this boot'
}
if ($bootLog -match 'Warning:.*(Timed out waiting for node IPv4|No valid persisted node IPv4|retains APIPA)') {
    throw 'Reboot guard reported an unhealthy network state'
}
if ((Get-Service kubelet).Status -ne 'Running') { throw 'Kubelet is not running after reboot' }
Import-Module 'C:\k\hns.v2.psm1'
$networks = @(Get-HnsNetwork -Version 1 | Where-Object { $_.Name -in @('ext', 'azure') })
if ($networks.Count -eq 0) { throw 'Azure CNI HNS networks are missing after reboot' }
if ($networks | Where-Object { $_.ManagementIP -like '169.254.*' }) {
    throw 'HNS retains APIPA ManagementIP after reboot'
}
Write-Output 'Node reset and IPv4 readiness completed successfully in this boot'
`

func validateWindowsPodEgress(ctx context.Context, s *Scenario) error {
	images, err := components.GetServercoreImagesForVHD(s.VHD)
	if err != nil {
		return err
	}
	cached, err := listCachedImagesWindows(ctx, s)
	if err != nil {
		return err
	}
	images, err = keepCachedImages(ctx, images, cached)
	if err != nil {
		return err
	}
	label := uniqueKubernetesResourceName("windows-reboot")
	selector := "agentbaker-egress=" + label
	pod := debugPodWindows(s, "reboot-egress", images[0])
	pod.Labels = map[string]string{"agentbaker-egress": label}
	return startPodAndCheckItRunsWithValidation(ctx, s, pod, func() error {
		running, err := s.Runtime.Kube.WaitUntilPodRunning(ctx, pod.Namespace, selector, "")
		if err != nil {
			return err
		}
		result, err := execOnPod(ctx, s.Runtime.Kube, running.Namespace, running.Name, []string{
			"powershell.exe", "-NoProfile", "-NonInteractive", "-Command",
			`$ErrorActionPreference = 'Stop'; $response = Invoke-WebRequest -UseBasicParsing -Uri 'https://mcr.microsoft.com/v2/' -TimeoutSec 30; if ($response.StatusCode -ne 200) { throw "Registry connectivity returned $($response.StatusCode)" }`,
		})
		if err != nil {
			return fmt.Errorf("execute pod outbound HTTPS check: %w", err)
		}
		if result.exitCode != "0" {
			return fmt.Errorf("pod outbound HTTPS check failed: %s", result)
		}
		return nil
	})
}
