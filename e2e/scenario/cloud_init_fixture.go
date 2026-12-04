package scenario

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
)

const cloudInitRepositoryEndpoint = "http://127.0.0.1:17885"
const cloudInitStateDir = "/var/lib/anc-cloud-integration"

// init-cloud runs the VHD binary, which also owns the refresh schedule. The fixture installs the
// PR-built ANC there, simulating a VHD built from this change, and as the hotfix used to provision.
const cloudInitANCPath = "/opt/azure/containers/aks-node-controller"
const cloudInitHotfixPath = "/opt/azure/containers/aks-node-controller-hotfix"
const cloudInitLegacyPath = "/opt/azure/containers/init-aks-cloud.sh"
const cloudInitLegacyLog = cloudInitStateDir + "/legacy-init-called"
const cloudInitMarkerPath = "/run/aks/init-aks-cloud.done"

type cloudInitializationArtifacts struct {
	ANC, Proxy, SHA256 string
}

func buildCloudInitializationArtifacts(ctx context.Context, arch string) (cloudInitializationArtifacts, error) {
	root, err := findRepoRoot()
	if err != nil {
		return cloudInitializationArtifacts{}, err
	}
	artifacts := cloudInitializationArtifacts{}
	for _, build := range []struct {
		directory string
		args      []string
		url       *string
		hash      bool
	}{
		{"aks-node-controller", []string{goBuildCommand}, &artifacts.ANC, true},
		{"e2e/cmd/cloud-repo-proxy", []string{goBuildCommand}, &artifacts.Proxy, false},
	} {
		binary, err := compileLinuxGoBinary(ctx, arch, filepath.Join(root, build.directory), build.args)
		if err != nil {
			return artifacts, err
		}
		var digest string
		*build.url, digest, err = uploadCloudInitializationArtifact(ctx, binary, build.hash)
		if err != nil {
			return artifacts, err
		}
		if build.hash {
			artifacts.SHA256 = digest
		}
	}
	return artifacts, nil
}

func uploadCloudInitializationArtifact(ctx context.Context, binary *os.File, hashBinary bool) (string, string, error) {
	location, digest, uploadErr := func() (string, string, error) {
		digest := ""
		if hashBinary {
			hash := sha256.New()
			if _, err := io.Copy(hash, binary); err != nil {
				return "", "", fmt.Errorf("hash PR-built ANC: %w", err)
			}
			digest = hex.EncodeToString(hash.Sum(nil))
			if _, err := binary.Seek(0, io.SeekStart); err != nil {
				return "", "", fmt.Errorf("rewind PR-built ANC: %w", err)
			}
		}
		location, err := uploadAKSNodeController(ctx, binary)
		return location, digest, err
	}()
	cleanupErr := errors.Join(binary.Close(), os.Remove(binary.Name()), os.Remove(filepath.Dir(binary.Name())))
	return location, digest, errors.Join(uploadErr, cleanupErr)
}

func customDataWithCloudInitializationFixture(encoded string, artifacts cloudInitializationArtifacts) (string, error) {
	data, err := base64.StdEncoding.DecodeString(encoded)
	if err != nil {
		return "", fmt.Errorf("decode cloud initialization custom data: %w", err)
	}
	if strings.Count(string(data), hotfixMarker) != 1 {
		return "", fmt.Errorf("cloud initialization fixture requires exactly one hotfix marker")
	}
	digest, err := hex.DecodeString(artifacts.SHA256)
	if err != nil || len(digest) != sha256.Size {
		return "", fmt.Errorf("cloud initialization fixture requires an ANC SHA256")
	}
	for _, raw := range []string{artifacts.ANC, artifacts.Proxy} {
		parsed, parseErr := url.Parse(raw)
		if parseErr != nil || parsed.Scheme != "https" || parsed.Host == "" ||
			strings.ContainsAny(raw, "\r\n`$\\\"") {
			return "", fmt.Errorf("invalid cloud initialization artifact URL")
		}
	}
	script := strings.NewReplacer(
		"@ANC_URL@", strconv.Quote(artifacts.ANC),
		"@PROXY_URL@", strconv.Quote(artifacts.Proxy),
		"@ANC_SHA256@", artifacts.SHA256,
	).Replace(cloudInitializationBootstrap)
	result := strings.Replace(string(data), hotfixMarker, script, 1)
	if len(result) > 64*1024 {
		return "", fmt.Errorf("cloud initialization fixture exceeds the Azure CustomData limit")
	}
	return base64.StdEncoding.EncodeToString([]byte(result)), nil
}

// The observer is inserted after the shebang of the VHD's actual initializer instead
// of wrapping it: the script records its own path in its ca-refresh cron entry.
// Each call logs "<arguments>|<executable ancestry>".
// The PR-built ANC is verified before it replaces either binary, and each replacement is
// renamed into place. The launcher has not started yet: only this boothook starts it.
// The boothook runs inside cloud-init's network stage, which is ordered before
// sysinit.target and network-online.target, so the proxy unit must not wait for either
// (see aks-node-controller.service). No "||" may follow the subshell: that would disable
// errexit inside it.
const cloudInitializationBootstrap = `(
set -euo pipefail
trap 'echo "cloud initialization integration setup failed" >&2' ERR
state=/var/lib/anc-cloud-integration
mkdir -p "$state"
chmod 0700 "$state"
legacy=/opt/azure/containers/init-aks-cloud.sh
if ! grep -Fq /var/lib/anc-cloud-integration/legacy-init-called "$legacy"; then
    test "$(head -n 1 "$legacy")" = '#!/bin/bash'
    original="$(mktemp)"
    cp "$legacy" "$original"
    {
        head -n 1 "$original"
        cat <<'CLOUD_INIT_OBSERVER'
( pid=$$ chain=
while [ -n "$pid" ] && [ "$pid" -gt 1 ]; do
    chain="$chain $(readlink "/proc/$pid/exe" 2>/dev/null)"
    pid="$(awk '$1 == "PPid:" {print $2}' "/proc/$pid/status" 2>/dev/null)"
done
printf '%s|%s\n' "$*" "$chain" >> /var/lib/anc-cloud-integration/legacy-init-called ) || true
CLOUD_INIT_OBSERVER
        tail -n +2 "$original"
    } > "$legacy"
    rm -f "$original"
fi
curl --fail --silent --show-error --retry 5 @ANC_URL@ -o "$state/aks-node-controller"
curl --fail --silent --show-error --retry 5 @PROXY_URL@ -o "$state/repository-proxy"
printf '%s\n' '@ANC_SHA256@' > "$state/anc.sha256"
printf '%s  %s\n' '@ANC_SHA256@' "$state/aks-node-controller" | sha256sum --check -
chmod 0755 "$state/repository-proxy"
for anc in /opt/azure/containers/aks-node-controller /opt/azure/containers/aks-node-controller-hotfix; do
    install -m 0755 "$state/aks-node-controller" "$anc.fixture"
    mv -f "$anc.fixture" "$anc"
done
cat > /etc/systemd/system/anc-cloud-repository-fixture.service <<'CLOUD_REPOSITORY_UNIT'
[Unit]
Description=AgentBaker E2E vendor repository proxy
DefaultDependencies=no
[Service]
ExecStart=/var/lib/anc-cloud-integration/repository-proxy
Restart=on-failure
CLOUD_REPOSITORY_UNIT
systemctl daemon-reload
systemctl start anc-cloud-repository-fixture.service
for attempt in $(seq 1 30); do
    if curl --fail --silent http://127.0.0.1:17885/anc-integration/stats > /dev/null; then break; fi
    sleep 1
done
curl --fail --silent --show-error http://127.0.0.1:17885/anc-integration/stats > /dev/null
)
`
