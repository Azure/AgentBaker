package scenario

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	aksnodeconfigv1 "github.com/Azure/agentbaker/aks-node-controller/pkg/gen/aksnodeconfig/v1"
	"github.com/Azure/agentbaker/e2e/config"
	"github.com/Azure/agentbaker/e2e/logging"
	"github.com/Azure/agentbaker/e2e/toolkit"
)

// NodeServiceNPD exercises the aks-node-service POC (node-service/) against the real
// node-problem-detector.service baked into the VHD. The manager is built from this checkout
// and uploaded at test time, so no VHD change is needed. The validation script covers a
// committed update, a rejected update, an automatic rollback on failed health, crash
// recovery of an interrupted transaction, and an explicit rollback to the VHD baseline.
func init() {
	Register(&Scenario{
		Name:        "NodeServiceNPD/Ubuntu2404",
		Description: "Tests aks-node-service config updates, health-gated rollback and crash recovery for node-problem-detector",
		Config: Config{
			Cluster:                ClusterKubenet,
			VHD:                    config.VHDUbuntu2404Gen2Containerd,
			BootstrapConfigMutator: EmptyBootstrapConfigMutator,
			AKSNodeConfigMutator:   func(_ *Cluster, _ *aksnodeconfigv1.Configuration) {},
			Validator:              ValidateNodeServiceNPD,
		},
	})
}

var cachedCompileAndUploadNodeService = toolkit.Memoize(compileAndUploadNodeService)

func ValidateNodeServiceNPD(ctx context.Context, s *Scenario) error {
	baked, err := fileExist(ctx, s, "/etc/node-problem-detector.d/skip_vhd_npd")
	if err != nil {
		return fmt.Errorf("check NPD skip marker: %w", err)
	}
	if !baked {
		return errors.New("NPD is not AgentBaker-owned on this VHD (no skip_vhd_npd marker); aks-node-service has nothing to manage")
	}
	if _, err := execScriptOnVMForScenarioValidateExitCode(ctx, s,
		"dpkg-query -W -f='${db:Status-Status}' node-problem-detector-aks-config | grep -qx installed", 0,
		"node-problem-detector-aks-config is not installed"); err != nil {
		return err
	}
	url, err := cachedCompileAndUploadNodeService(ctx, s.VHD.Arch)
	if err != nil {
		return fmt.Errorf("prepare aks-node-service binary: %w", err)
	}
	script, err := os.ReadFile(repoPath("e2e/scenario/validate_node_service.sh"))
	if err != nil {
		return fmt.Errorf("read aks-node-service validation script: %w", err)
	}
	command := "sudo /bin/bash <<'NODE_SERVICE_VALIDATION'\nexport NODE_SERVICE_URL=" + shellQuote(url) + "\n" +
		string(script) + "\nNODE_SERVICE_VALIDATION\n"
	result, err := execScriptOnVMForScenarioValidateExitCode(ctx, s, command, 0, "aks-node-service validation failed")
	if err != nil {
		return err
	}
	logging.Logf(ctx, "aks-node-service validation: %s", strings.TrimSpace(result.stdout))
	return nil
}

func compileAndUploadNodeService(ctx context.Context, arch string) (string, error) {
	repoRoot, err := findRepoRoot()
	if err != nil {
		return "", err
	}
	outDir, err := os.MkdirTemp("", "aks-node-service-out-*")
	if err != nil {
		return "", fmt.Errorf("create aks-node-service output directory: %w", err)
	}
	defer os.RemoveAll(outDir)
	outPath := filepath.Join(outDir, "aks-node-service-"+arch)

	cmd := exec.CommandContext(ctx, "go", "build", "-o", outPath, ".")
	cmd.Dir = filepath.Join(repoRoot, "node-service")
	cmd.Env = append(os.Environ(), "CGO_ENABLED=0", "GOOS=linux", "GOARCH="+arch)
	logging.Logf(ctx, "compiling aks-node-service: %q", cmd.String())
	if out, err := cmd.CombinedOutput(); err != nil {
		return "", fmt.Errorf("compile aks-node-service: %w: %s", err, out)
	}

	binary, err := os.Open(outPath)
	if err != nil {
		return "", fmt.Errorf("open compiled aks-node-service: %w", err)
	}
	defer binary.Close()
	blobPath := fmt.Sprintf("%s/aks-node-service-%s-%s", time.Now().UTC().Format("2006-01-02-15-04-05"), arch, randomLowercaseString(6))
	url, err := config.Azure.UploadAndGetSignedLink(ctx, blobPath, binary)
	if err != nil {
		return "", fmt.Errorf("upload aks-node-service binary: %w", err)
	}
	return url, nil
}
