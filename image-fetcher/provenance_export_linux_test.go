package main

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
)

//nolint:gocognit
func TestBuildProvenanceUnprivilegedExport(t *testing.T) {
	if os.Getenv("IMAGE_FETCHER_PROVENANCE_EXPORT_TEST") != "1" {
		t.Skip("requires an isolated user namespace mapping root and UID/GID 1000")
	}
	if os.Geteuid() != 0 {
		t.Fatal("run the permission regression as namespace root")
	}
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
	if err := json.Unmarshal(data, &builder); err != nil {
		t.Fatal(err)
	}
	var stage, cleanup, download string
	for _, step := range builder.Provisioners {
		if step.Destination == "node-image-provenance.json" {
			download = step.Source
		}
		var lines []string
		if len(step.Inline) != 0 {
			if step.Inline[0] == '"' {
				var line string
				if err := json.Unmarshal(step.Inline, &line); err != nil {
					t.Fatal(err)
				}
				lines = []string{line}
			} else if err := json.Unmarshal(step.Inline, &lines); err != nil {
				t.Fatal(err)
			}
		}
		for _, line := range lines {
			if strings.HasPrefix(line, "sudo install ") && strings.Contains(line, "node-image-provenance.json") {
				stage = strings.TrimPrefix(line, "sudo ")
			}
			if line == "rm -f /home/packer/node-image-provenance.json" {
				cleanup = line
			}
		}
	}
	if stage == "" || cleanup == "" || download == "" {
		t.Fatal("missing staged provenance export")
	}
	for _, test := range []struct {
		name string
		dir  os.FileMode
		file os.FileMode
	}{
		{"restricted-file", 0755, 0640},
		{"restricted-directory", 0700, 0644},
	} {
		t.Run(test.name, func(t *testing.T) {
			root := t.TempDir()
			for _, dir := range []string{root, filepath.Dir(root)} {
				if err := os.Chmod(dir, 0755); err != nil {
					t.Fatal(err)
				}
			}
			source := filepath.Join(root, "opt/azure/containers/node-image-provenance.json")
			exportDir := filepath.Join(root, "home/packer")
			for _, relative := range []string{"opt", "opt/azure", "opt/azure/containers", "home", "home/packer"} {
				dir := filepath.Join(root, relative)
				if err := os.Mkdir(dir, 0755); err != nil {
					t.Fatal(err)
				}
				if err := os.Chmod(dir, 0755); err != nil {
					t.Fatal(err)
				}
			}
			if err := os.Chmod(filepath.Dir(source), test.dir); err != nil {
				t.Fatal(err)
			}
			const manifest = `{"schemaVersion":1,"sourceCommit":"frozen","files":[]}`
			if err := os.WriteFile(source, []byte(manifest), test.file); err != nil {
				t.Fatal(err)
			}
			if err := os.Chmod(source, test.file); err != nil {
				t.Fatal(err)
			}
			if err := os.Chown(exportDir, 1000, 1000); err != nil {
				t.Fatal(err)
			}
			if err := os.Chmod(exportDir, 0700); err != nil {
				t.Fatal(err)
			}
			reader := &syscall.SysProcAttr{Credential: &syscall.Credential{Uid: 1000, Gid: 1000}}
			command := exec.Command("cat", source)
			command.SysProcAttr = reader
			if err := command.Run(); err == nil {
				t.Fatal("old direct download unexpectedly crossed the hardened permission boundary")
			}
			translate := func(line string) []string {
				args := strings.Fields(line)
				for i, arg := range args {
					switch {
					case arg == "packer":
						args[i] = "1000"
					case strings.HasPrefix(arg, "/"):
						args[i] = filepath.Join(root, arg)
					}
				}
				return args
			}
			args := translate(stage)
			if output, err := exec.Command("install", args[1:]...).CombinedOutput(); err != nil {
				t.Fatalf("stage export: %v: %s", err, output)
			}
			export := filepath.Join(root, download)
			command = exec.Command("cat", export)
			command.SysProcAttr = reader
			if output, err := command.Output(); err != nil || string(output) != manifest {
				t.Fatalf("unprivileged export differs: %v: %s", err, output)
			}
			if info, err := os.Stat(export); err != nil {
				t.Fatal(err)
			} else if stat, ok := info.Sys().(*syscall.Stat_t); !ok || info.Mode().Perm() != 0600 || stat.Uid != 1000 {
				t.Fatal("export is not private and owned by the downloader")
			}
			args = translate(cleanup)
			command = exec.Command("rm", args[1:]...)
			command.SysProcAttr = reader
			if output, err := command.CombinedOutput(); err != nil {
				t.Fatalf("cleanup export: %v: %s", err, output)
			}
			if _, err := os.Stat(export); !os.IsNotExist(err) {
				t.Fatal("export copy remains before capture")
			}
			if info, err := os.Stat(source); err != nil {
				t.Fatal(err)
			} else if stat, ok := info.Sys().(*syscall.Stat_t); !ok || info.Mode().Perm() != test.file || stat.Uid != 0 {
				t.Fatal("baked provenance protection changed")
			}
		})
	}
}
