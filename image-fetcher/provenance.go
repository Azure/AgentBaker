package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/pelletier/go-toml/v2"
	"github.com/urfave/cli/v3"
)

type installedFile struct {
	Path   string `json:"path"`
	SHA256 string `json:"sha256,omitempty"`
	Absent bool   `json:"absent,omitempty"`
}

type imageBuildProvenance struct {
	SchemaVersion       int             `json:"schemaVersion"`
	CapturedAt          time.Time       `json:"capturedAt"`
	Phase               string          `json:"phase"`
	SourceCommit        string          `json:"sourceCommit"`
	BuildID             string          `json:"buildID"`
	NodeImageVersion    string          `json:"nodeImageVersion"`
	RuntimeVersion      string          `json:"runtimeVersion"`
	RuntimeConfigSchema int             `json:"runtimeConfigSchema"`
	RuntimeConfigSHA256 string          `json:"runtimeConfigSHA256"`
	Snapshotter         string          `json:"snapshotter"`
	Imports             []string        `json:"imports"`
	Files               []installedFile `json:"files"`
}

func buildProvenance(ctx context.Context, cmd *cli.Command) error {
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	config, err := effectiveContainerdConfig(ctx)
	if err != nil {
		return err
	}
	runtimeBinary, err := exec.LookPath("containerd")
	if err != nil {
		return err
	}
	version, err := exec.CommandContext(ctx, runtimeBinary, "--version").Output()
	if err != nil {
		return fmt.Errorf("reading installed runtime version: %w", err)
	}
	manifest, err := collectBuildProvenance("/", runtimeBinary, config)
	if err != nil {
		return err
	}
	manifest.RuntimeVersion = strings.TrimSpace(string(version))
	manifest.SourceCommit = cmd.String("source-commit")
	manifest.BuildID = cmd.String("build-id")
	manifest.NodeImageVersion = cmd.String(nodeImageVersionFlag)
	data, err := json.MarshalIndent(manifest, "", "  ")
	if err != nil {
		return err
	}
	// #nosec G306 -- Only hashes/public metadata; the unprivileged Packer downloader must read it.
	return os.WriteFile(cmd.String(outputPathFlag), data, 0644)
}

func collectBuildProvenance(root, runtimeBinary string, effective []byte) (imageBuildProvenance, error) {
	result := imageBuildProvenance{
		SchemaVersion: 1, CapturedAt: time.Now().UTC(), Phase: "installed-after-cleanup-before-capture",
		RuntimeConfigSHA256: sha256String(effective), Files: []installedFile{}, Imports: []string{},
	}
	var config struct {
		Version int      `toml:"version"`
		Imports []string `toml:"imports"`
	}
	if err := toml.Unmarshal(effective, &config); err != nil {
		return result, err
	}
	result.RuntimeConfigSchema = config.Version
	var err error
	result.Snapshotter, err = snapshotterFromConfig(effective)
	if err != nil {
		return result, err
	}
	result.Files, err = installedProvenanceFiles(root, runtimeBinary, config.Imports)
	result.Imports = append(result.Imports, config.Imports...)
	sort.Strings(result.Imports)
	return result, err
}

func installedProvenanceFiles(root, runtimeBinary string, imports []string) ([]installedFile, error) {
	paths := []string{
		"/opt/azure/containers/aks-node-controller", "/opt/azure/containers/image-fetcher",
		"/opt/azure/containers/provision.sh", "/opt/azure/containers/provision_source.sh",
		"/opt/azure/containers/aks-node-controller-launcher.sh", runtimeBinary,
	}
	// Record absence explicitly: a normal VHD can receive its cluster-specific
	// config only at nodePrep. Build-time defaults are not measured-node policy.
	paths = append(paths, "/etc/containerd/config.toml")
	patterns := append([]string{
		"/opt/azure/containers/*.sh", "/etc/containerd/certs.d/*/*",
		"/opt/azure/containers/lps-default-image-cache-cold/*.py",
		"/opt/azure/containers/lps-default-image-cache-cold/*.sh",
		"/opt/azure/containers/lps-default-image-cache-cold/*.json",
	}, imports...)
	matches, err := expandProvenancePaths(root, patterns)
	if err != nil {
		return nil, err
	}
	paths = append(paths, matches...)
	sort.Strings(paths)
	files := make([]installedFile, 0, len(paths))
	previous := ""
	for _, path := range paths {
		if previous == path {
			continue
		}
		previous = path
		data, readErr := os.ReadFile(filepath.Join(root, path))
		if readErr != nil && (path != "/etc/containerd/config.toml" || !os.IsNotExist(readErr)) {
			return nil, fmt.Errorf("hashing installed file %s: %w", path, readErr)
		}
		file := installedFile{Path: path, Absent: os.IsNotExist(readErr)}
		if readErr == nil {
			file.SHA256 = sha256String(data)
		}
		files = append(files, file)
	}
	return files, nil
}

func expandProvenancePaths(root string, patterns []string) ([]string, error) {
	var result []string
	for _, pattern := range patterns {
		paths, err := filepath.Glob(filepath.Join(root, pattern))
		if err != nil {
			return result, err
		}
		for _, path := range paths {
			info, err := os.Stat(path)
			if err != nil {
				return result, err
			}
			if info.IsDir() {
				continue
			}
			relative, err := filepath.Rel(root, path)
			if err != nil {
				return result, err
			}
			result = append(result, "/"+relative)
		}
	}
	return result, nil
}

func sha256String(data []byte) string {
	digest := sha256.Sum256(data)
	return hex.EncodeToString(digest[:])
}
