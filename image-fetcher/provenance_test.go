package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

//nolint:gocognit
func TestBuildProvenanceInstalledHashesAndExtraction(t *testing.T) {
	root := t.TempDir()
	files := map[string]string{
		"/opt/azure/containers/aks-node-controller":                                  "installed-anc",
		"/opt/azure/containers/image-fetcher":                                        "installed-fetcher",
		"/opt/azure/containers/provision.sh":                                         "installed-cse",
		"/opt/azure/containers/provision_source.sh":                                  "installed-helpers",
		"/opt/azure/containers/aks-node-controller-launcher.sh":                      "installed-launcher",
		"/usr/bin/containerd":                                                        "installed-containerd",
		"/etc/containerd/conf.d/import.toml":                                         "password = 'do-not-export'",
		"/opt/azure/containers/lps-default-image-cache-cold/observe.py":              "installed-cold-observer",
		"/opt/azure/containers/lps-default-image-cache-cold/hooks.sh":                "installed-cold-hook",
		"/opt/azure/containers/lps-default-image-cache-cold/expected-inventory.json": "installed-cold-inventory",
		"/opt/azure/containers/lps-default-image-cache-cold/cache-input-record.json": "installed-cold-recipe",
	}
	for path, data := range files {
		full := filepath.Join(root, path)
		if err := os.MkdirAll(filepath.Dir(full), 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(full, []byte(data), 0600); err != nil {
			t.Fatal(err)
		}
	}
	effective := []byte(`version = 4
imports = ["/etc/containerd/conf.d/*.toml"]
[plugins."io.containerd.cri.v1.images"]
snapshotter = "overlayfs"
[plugins."io.containerd.cri.v1.images".registry.configs.example.auth]
password = "do-not-export"
`)
	manifest, err := collectBuildProvenance(root, "/usr/bin/containerd", effective)
	if err != nil {
		t.Fatal(err)
	}
	data, err := json.Marshal(manifest)
	if err != nil || strings.Contains(string(data), "do-not-export") {
		t.Fatalf("secret data escaped manifest: %v", err)
	}
	var extracted imageBuildProvenance
	if err := json.Unmarshal(data, &extracted); err != nil {
		t.Fatal(err)
	}
	if extracted.RuntimeConfigSchema != 4 || extracted.Snapshotter != "overlayfs" ||
		extracted.RuntimeConfigSHA256 != sha256String(effective) {
		t.Fatal("effective runtime provenance was not preserved")
	}
	for _, entry := range extracted.Files {
		if entry.Path == "/etc/containerd/config.toml" {
			if !entry.Absent || entry.SHA256 != "" {
				t.Fatal("missing build-time config must be explicit, not invented")
			}
			continue
		}
		if entry.SHA256 != sha256String([]byte(files[entry.Path])) {
			t.Fatalf("installed hash mismatch: %s", entry.Path)
		}
		delete(files, entry.Path)
	}
	if len(files) != 0 {
		t.Fatalf("missing installed file hashes: %v", files)
	}
	if err := os.Remove(filepath.Join(root, "/opt/azure/containers/image-fetcher")); err != nil {
		t.Fatal(err)
	}
	if _, err := collectBuildProvenance(root, "/usr/bin/containerd", effective); err == nil {
		t.Fatal("missing retained image-fetcher must block capture")
	}
}

func TestBuildProvenanceCaptureAndArtifactOrder(t *testing.T) {
	data, err := os.ReadFile("../vhdbuilder/packer/vhd-image-builder-base.json")
	if err != nil {
		t.Fatal(err)
	}
	var builder struct {
		Provisioners []struct {
			Inline      json.RawMessage `json:"inline"`
			Source      string          `json:"source"`
			Destination string          `json:"destination"`
		} `json:"provisioners"`
	}
	if err = json.Unmarshal(data, &builder); err != nil {
		t.Fatal(err)
	}
	var sequence strings.Builder
	for _, step := range builder.Provisioners {
		sequence.Write(step.Inline)
		sequence.WriteString("\n")
		if step.Destination == "node-image-provenance.json" {
			sequence.WriteString("download:" + step.Source + "\n")
		}
	}
	last := -1
	for _, marker := range []string{
		"/cleanup-vhd.sh",
		"image-fetcher build-provenance",
		"sudo install -o packer -g packer -m 0600",
		"download:/home/packer/node-image-provenance.json",
		"rm -f /home/packer/node-image-provenance.json",
		"waagent -force -deprovision",
	} {
		index := strings.Index(sequence.String(), marker)
		if index <= last {
			t.Fatalf("missing or out-of-order provenance step %q: position %d after %d", marker, index, last)
		}
		last = index
	}
	pipeline, err := os.ReadFile("../.pipelines/templates/.builder-release-template.yaml")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(pipeline), "Contents: 'node-image-provenance.json'") ||
		!strings.Contains(string(pipeline), "targetPath: '$(Build.ArtifactStagingDirectory)'") {
		t.Fatal("installed provenance is not exported through existing artifacts")
	}
}
