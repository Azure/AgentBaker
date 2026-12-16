//go:build !windows

package generalize

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/Azure/agentbaker/aks-node-controller/config"
	"github.com/Azure/agentbaker/aks-node-controller/pkg/nodeconfigutils"
)

func TestGeneralize(t *testing.T) {
	newGeneralizer := func(t *testing.T) (*Generalizer, string) {
		root := t.TempDir()
		writeUnderRoot(t, root, config.OSReleasePath, "ID=ubuntu\n")
		// The fake crontab is empty.
		return &Generalizer{KeepAgent: true, rootDir: root, execCmd: func(*exec.Cmd) error { return nil }}, root
	}

	t.Run("removes per-node state and keeps basePrep and agent state", func(t *testing.T) {
		g, root := newGeneralizer(t)
		machineID := writeUnderRoot(t, root, "/etc/machine-id", "0123456789abcdef\n")
		before, err := os.Stat(machineID)
		require.NoError(t, err)
		for _, p := range nodeStatePaths {
			writeUnderRoot(t, root, p, "x")
		}
		features := writeUnderRoot(t, root, nodeconfigutils.EnabledFeaturesFilePath, "ENABLE_NATIVE_CLOUD_INIT=true\n")
		kept := []string{
			writeUnderRoot(t, root, "/opt/azure/containers/base_prep.complete", "x"),
			writeUnderRoot(t, root, "/var/lib/waagent/provisioned", "x"),
			writeUnderRoot(t, root, "/opt/azure/containers/aks-node-controller", "x"),
		}

		require.NoError(t, g.Run(context.Background()))

		after, err := os.Stat(machineID)
		require.NoError(t, err)
		assert.Zero(t, after.Size())
		assert.True(t, os.SameFile(before, after), "machine-id must be truncated in place, not replaced")
		for _, p := range nodeStatePaths {
			assert.NoFileExists(t, filepath.Join(root, p))
		}
		assert.NoFileExists(t, features, "clones without enabled features must not inherit the captured file")
		for _, p := range kept {
			assert.FileExists(t, p)
		}
	})

	t.Run("fails when a per-node file cannot be removed", func(t *testing.T) {
		g, root := newGeneralizer(t)
		writeUnderRoot(t, root, "/etc/machine-id", "id\n")
		// A non-empty directory makes os.Remove fail with an error other than not-exist.
		writeUnderRoot(t, root, filepath.Join(config.Linux().ProvisionCompleteFilePath, "child"), "x")

		assert.Error(t, g.Run(context.Background()))
	})

	t.Run("keep-agent skips image-only steps", func(t *testing.T) {
		var cmds []string
		g, root := newGeneralizer(t)
		g.execCmd = func(cmd *exec.Cmd) error {
			cmds = append(cmds, strings.Join(cmd.Args, " "))
			return nil
		}
		writeUnderRoot(t, root, "/etc/machine-id", "id\n")
		artifact := writeUnderRoot(t, root, buildArtifactPaths[0], "key")
		anchor := writeUnderRoot(t, root, "/boot/loader/credentials/nvpcr-anchor.abc.cred", "cred")
		logs := []string{
			"/var/log/secure",
			"/var/log/secure.1",
			"/var/log/auth.log.2.gz",
			"/var/log/wtmp",
			"/var/log/journal/build-machine/system.journal",
		}
		for _, path := range logs {
			writeUnderRoot(t, root, path, "node logs")
		}

		require.NoError(t, g.Run(context.Background()))
		assert.Equal(t, []string{"crontab -l"}, cmds)
		assert.FileExists(t, artifact)
		assert.FileExists(t, anchor)
		for _, path := range logs {
			content, err := os.ReadFile(filepath.Join(root, path))
			require.NoError(t, err)
			assert.Equal(t, "node logs", string(content))
		}
	})

	t.Run("does not touch boot state on non-ACL", func(t *testing.T) {
		g, root := newGeneralizer(t)
		writeUnderRoot(t, root, "/etc/machine-id", "id\n")
		writeUnderRoot(t, root, "/boot/acl/uki-addons/firstboot.addon.efi", "addon")

		require.NoError(t, g.Run(context.Background()))
		assert.NoFileExists(t, filepath.Join(root, "/boot/flatcar/first_boot"))
	})

	t.Run("fails when os-release is missing", func(t *testing.T) {
		g, root := newGeneralizer(t)
		writeUnderRoot(t, root, "/etc/machine-id", "id\n")
		require.NoError(t, os.Remove(filepath.Join(root, config.OSReleasePath)))

		assert.Error(t, g.Run(context.Background()))
	})
}

func TestGeneralizeACLFirstBoot(t *testing.T) {
	for _, tc := range []struct {
		name        string
		osRelease   string
		ukis        []string
		addonExists bool
		noSource    bool
		wantUKI     string
		wantErr     bool
	}{
		{name: "ACL restores addon for UAPI UKI", osRelease: "ID=azurelinux\nVARIANT_ID=\"azurecontainerlinux\"\n",
			ukis: []string{"vmlinuz-6.6.efi"}, wantUKI: "vmlinuz-6.6.efi"},
		{name: "ACL restores addon for legacy UKI", osRelease: "ID=azurecontainerlinux\n",
			ukis: []string{aclLegacyUKIName}, wantUKI: aclLegacyUKIName},
		{name: "ACL picks first UKI by name", osRelease: "ID=azurecontainerlinux\n",
			ukis: []string{"vmlinuz-6.6.efi", aclLegacyUKIName}, wantUKI: aclLegacyUKIName},
		{name: "ACL keeps an existing addon", osRelease: "ID=azurecontainerlinux\n",
			ukis: []string{"vmlinuz-6.6.efi"}, wantUKI: "vmlinuz-6.6.efi", addonExists: true},
		{name: "ACL without addon source sets only the marker", osRelease: "ID=azurecontainerlinux\n",
			noSource: true},
		{name: "ACL fails without UKI", osRelease: "ID=azurecontainerlinux\n", wantErr: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := t.TempDir()
			writeUnderRoot(t, root, "/etc/machine-id", "id\n")
			writeUnderRoot(t, root, config.OSReleasePath, tc.osRelease)
			require.NoError(t, os.MkdirAll(filepath.Join(root, filepath.Dir("/boot/flatcar/first_boot")), 0o755))
			if !tc.noSource {
				writeUnderRoot(t, root, "/boot/acl/uki-addons/firstboot.addon.efi", "signed addon")
			}
			for _, uki := range tc.ukis {
				writeUnderRoot(t, root, filepath.Join("/boot/EFI/Linux", uki), "uki")
			}
			// A directory with a UKI-like name must be ignored.
			require.NoError(t, os.MkdirAll(filepath.Join(root, "/boot/EFI/Linux", "vmlinuz-0.efi"), 0o755))
			if tc.addonExists {
				writeUnderRoot(t, root, filepath.Join("/boot/EFI/Linux", tc.wantUKI+".extra.d", "firstboot.addon.efi"), "existing")
			}

			err := (&Generalizer{KeepAgent: true, rootDir: root, execCmd: func(*exec.Cmd) error { return nil }}).Run(context.Background())
			if tc.wantErr {
				assert.Error(t, err)
				return
			}
			require.NoError(t, err)
			assert.FileExists(t, filepath.Join(root, "/boot/flatcar/first_boot"))
			if tc.noSource {
				return
			}
			content, err := os.ReadFile(filepath.Join(root, "/boot/EFI/Linux", tc.wantUKI+".extra.d", "firstboot.addon.efi"))
			require.NoError(t, err)
			want := "signed addon"
			if tc.addonExists {
				want = "existing"
			}
			assert.Equal(t, want, string(content))
		})
	}
}

func TestGeneralizeRemovesCertificateRefreshCron(t *testing.T) {
	const kept = "5 2 * * * /usr/bin/keep-me\n" +
		"0 19 * * * \"/opt/azure/containers/init-aks-cloud.sh\" ca-refresh \"usnateast\"\n"
	const native = "0 19 * * * PATH=/usr/sbin:/usr/bin \"/opt/azure/containers/aks-node-controller\" " +
		"refresh-cloud-certificates --location \"usnateast\"\n"
	for _, tc := range []struct {
		name, failArg, want string
		wantErr             bool
	}{
		{name: "removes only the aks-node-controller entry", want: kept},
		{name: "skips an unreadable crontab", failArg: "-l", want: kept + native},
		{name: "fails when the entry cannot be removed", failArg: "-", want: kept + native, wantErr: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := t.TempDir()
			writeUnderRoot(t, root, config.OSReleasePath, "ID=ubuntu\n")
			writeUnderRoot(t, root, "/etc/machine-id", "id\n")
			cron := kept + native
			g := &Generalizer{KeepAgent: true, rootDir: root, execCmd: func(cmd *exec.Cmd) error {
				require.Equal(t, "crontab", cmd.Args[0])
				switch cmd.Args[1] {
				case tc.failArg:
					return errors.New("exit status 1")
				case "-l":
					_, err := io.WriteString(cmd.Stdout, cron)
					return err
				default:
					data, err := io.ReadAll(cmd.Stdin)
					cron = string(data)
					return err
				}
			}}

			err := g.Run(context.Background())
			if tc.wantErr {
				require.ErrorContains(t, err, "RemoveCertificateRefreshSchedule")
			} else {
				require.NoError(t, err)
			}
			assert.Equal(t, tc.want, cron)
		})
	}
}

func TestGeneralizeRemovesCertificateRefreshUnits(t *testing.T) {
	root := t.TempDir()
	writeUnderRoot(t, root, config.OSReleasePath, "ID=flatcar\n")
	writeUnderRoot(t, root, "/etc/machine-id", "id\n")
	other := writeUnderRoot(t, root, "/etc/systemd/system/timers.target.wants/logrotate.timer", "x")
	link := filepath.Join(filepath.Dir(other), "azure-ca-refresh.timer")
	require.NoError(t, os.Symlink("/etc/systemd/system/azure-ca-refresh.timer", link))
	units := []string{
		link,
		writeUnderRoot(t, root, "/etc/systemd/system/azure-ca-refresh.timer", "[Timer]\n"),
		writeUnderRoot(t, root, "/etc/systemd/system/azure-ca-refresh.service", "[Service]\n"),
	}
	g := &Generalizer{KeepAgent: true, rootDir: root, execCmd: func(*exec.Cmd) error { return nil }}

	require.NoError(t, g.Run(context.Background()))

	for _, p := range units {
		assert.NoFileExists(t, p)
	}
	assert.FileExists(t, other)
}

// imageModeFixture is a root with the files that image mode reads, and a fake wireserver.
type imageModeFixture struct {
	g    *Generalizer
	root string
	cmds []string
	ws   *fakeWireserver
	// failCmd makes a command fail when its joined args start with this prefix.
	failCmd string
	// deprovisionOutput is the output of the fake waagent.
	deprovisionOutput string
	// keepAgentState makes the fake waagent leave /var/lib/waagent unchanged.
	keepAgentState bool
	// syslogUnits is the output of systemctl list-unit-files.
	syslogUnits string
}

func newImageModeFixture(t *testing.T, osRelease string) *imageModeFixture {
	t.Helper()
	f := &imageModeFixture{root: t.TempDir()}
	f.ws = newFakeWireserver(t)
	f.g = &Generalizer{rootDir: f.root, installer: f.ws.installer(), execCmd: func(cmd *exec.Cmd) error {
		joined := strings.Join(cmd.Args, " ")
		f.cmds = append(f.cmds, joined)
		if f.failCmd != "" && strings.HasPrefix(joined, f.failCmd) {
			return errors.New("exit status 1")
		}
		if strings.HasPrefix(joined, "systemctl list-unit-files ") {
			_, err := io.WriteString(cmd.Stdout, f.syslogUnits)
			return err
		}
		if filepath.Base(cmd.Path) == "waagent" {
			if !f.keepAgentState {
				stateDir := filepath.Join(f.root, walinuxagentStateDir)
				entries, _ := os.ReadDir(stateDir)
				for _, e := range entries {
					if err := os.RemoveAll(filepath.Join(stateDir, e.Name())); err != nil {
						return err
					}
				}
			}
			_, err := io.WriteString(cmd.Stdout, f.deprovisionOutput)
			return err
		}
		return nil
	}}
	writeUnderRoot(t, f.root, config.OSReleasePath, osRelease)
	writeUnderRoot(t, f.root, "/etc/machine-id", "id\n")
	writeUnderRoot(t, f.root, config.ComponentsFilePath, testWALinuxAgentComponentsJSON)
	writeUnderRoot(t, f.root, "/etc/waagent.conf", "AutoUpdate.Enabled=n\nAutoUpdate.UpdateToLatestVersion=y\n")
	return f
}

func TestGeneralizeImage(t *testing.T) {
	t.Run("runs all steps in order", func(t *testing.T) {
		f := newImageModeFixture(t, "ID=ubuntu\n")
		f.syslogUnits = "rsyslog.service enabled enabled\nsyslog.socket static -\n"
		for _, p := range buildArtifactPaths {
			writeUnderRoot(t, f.root, p, "x")
		}
		for _, p := range nodeStatePaths {
			writeUnderRoot(t, f.root, p, "x")
		}
		staleAgent := writeUnderRoot(t, f.root, "/var/lib/waagent/WALinuxAgent-2.9.0/bin", "x")
		authLog := writeUnderRoot(t, f.root, "/var/log/secure", "build login")
		journal := writeUnderRoot(t, f.root, "/var/log/journal/build-machine/system.journal", "build login")
		run := f.g.execCmd
		f.g.execCmd = func(cmd *exec.Cmd) error {
			if strings.Join(cmd.Args, " ") == "systemctl stop walinuxagent.service waagent.service" {
				// Agent installation happens after deprovision; its late writes must also be removed.
				require.NoError(t, os.WriteFile(authLog, []byte("late login"), 0o600))
				require.NoError(t, os.WriteFile(journal, []byte("late login"), 0o600))
			}
			return run(cmd)
		}

		require.NoError(t, f.g.Run(context.Background()))

		assert.Equal(t, []string{
			"systemctl daemon-reload",
			"systemctl disable --now containerd",
			"crontab -l",
			"systemctl kill --signal=SIGKILL gcd.service",
			"systemctl disable --now gcd.service",
			"systemctl mask --runtime walinuxagent.service waagent.service",
			"systemctl stop walinuxagent.service waagent.service azure-walinuxagent-logcollector.slice azure-vmextensions.slice",
			"waagent -force -deprovision+user",
			"systemctl stop walinuxagent.service waagent.service",
			"systemctl list-unit-files --no-legend --no-pager rsyslog.service syslog-ng.service syslog.socket",
			"systemctl mask --runtime --now rsyslog.service syslog.socket",
			"journalctl --relinquish-var",
			"mount --bind /dev/null " + authLog,
		}, f.cmds)
		content, err := os.ReadFile(authLog)
		require.NoError(t, err)
		assert.Empty(t, content)
		assert.NoDirExists(t, filepath.Dir(journal))
		for _, p := range append(append([]string{}, buildArtifactPaths...), nodeStatePaths...) {
			assert.NoFileExists(t, filepath.Join(f.root, p))
		}
		info, err := os.Stat(filepath.Join(f.root, "/etc/machine-id"))
		require.NoError(t, err)
		assert.Zero(t, info.Size())
		assert.Equal(t, os.FileMode(0o644), info.Mode().Perm())

		assert.FileExists(t, filepath.Join(f.root, walinuxagentStateDir, "WALinuxAgent-"+testWALinuxAgentVersion, "HandlerManifest.json"))
		assert.FileExists(t, filepath.Join(f.root, "/opt/walinuxagent/downloads", "WALinuxAgent-"+testWALinuxAgentVersion+".zip"))
		assert.NoFileExists(t, staleAgent)
		conf, err := os.ReadFile(filepath.Join(f.root, "/etc/waagent.conf"))
		require.NoError(t, err)
		assert.Equal(t, "AutoUpdate.Enabled=y\nAutoUpdate.UpdateToLatestVersion=n\n", string(conf))
		notes, err := os.ReadFile(filepath.Join(f.root, "/opt/azure/vhd-install.complete"))
		require.NoError(t, err)
		assert.Equal(t, "  - WALinuxAgent version "+testWALinuxAgentVersion+"\n", string(notes))
	})

	t.Run("OS-provided agent skips the pinned install", func(t *testing.T) {
		for _, osRelease := range []string{
			"ID=flatcar\n",
			"ID=azurecontainerlinux\n",
			"ID=azurelinux\nVARIANT_ID=osguard\n",
			"ID=azurelinux\nVARIANT_ID=AzureContainerLinux\n",
		} {
			f := newImageModeFixture(t, osRelease)
			writeUnderRoot(t, f.root, "/boot/acl/uki-addons/firstboot.addon.efi", "addon")
			writeUnderRoot(t, f.root, filepath.Join("/boot/EFI/Linux", aclLegacyUKIName), "uki")
			require.NoError(t, os.MkdirAll(filepath.Join(f.root, filepath.Dir("/boot/flatcar/first_boot")), 0o755))

			require.NoError(t, f.g.Run(context.Background()), osRelease)
			assert.Contains(t, f.cmds, "waagent -force -deprovision+user", osRelease)
			assert.Zero(t, f.ws.requests.Load(), osRelease)
			assert.NoDirExists(t, filepath.Join(f.root, walinuxagentStateDir), osRelease)
		}
	})

	t.Run("a failed step stops later steps", func(t *testing.T) {
		f := newImageModeFixture(t, "ID=ubuntu\n")
		f.failCmd = "systemctl disable"
		artifact := writeUnderRoot(t, f.root, buildArtifactPaths[0], "key")

		assert.Error(t, f.g.Run(context.Background()))
		assert.FileExists(t, artifact)
		content, err := os.ReadFile(filepath.Join(f.root, "/etc/machine-id"))
		require.NoError(t, err)
		assert.Equal(t, "id\n", string(content))
	})

	t.Run("fails when waagent deprovision fails", func(t *testing.T) {
		f := newImageModeFixture(t, "ID=ubuntu\n")
		f.failCmd = "waagent"

		assert.Error(t, f.g.Run(context.Background()))
		assert.NoDirExists(t, filepath.Join(f.root, walinuxagentStateDir, "WALinuxAgent-"+testWALinuxAgentVersion))
	})

	t.Run("fails when waagent deprovision logs a failure but exits 0", func(t *testing.T) {
		f := newImageModeFixture(t, "ID=ubuntu\n")
		f.deprovisionOutput = "Failed to run 'deprovision+user': OSError: [Errno 39] Directory not empty: '/var/lib/waagent/events'\n"

		assert.ErrorContains(t, f.g.Run(context.Background()), "Failed to run 'deprovision")
		assert.NoDirExists(t, filepath.Join(f.root, walinuxagentStateDir, "WALinuxAgent-"+testWALinuxAgentVersion))
	})

	t.Run("fails when waagent deprovision leaves agent state but exits 0", func(t *testing.T) {
		f := newImageModeFixture(t, "ID=ubuntu\n")
		f.keepAgentState = true
		cert := writeUnderRoot(t, f.root, "/var/lib/waagent/Certificates.pem", "cert")
		depth3 := writeUnderRoot(t, f.root, "/var/lib/waagent/events/a/b/too-deep.json", "x")
		var logs bytes.Buffer
		orig := slog.Default()
		slog.SetDefault(slog.New(slog.NewTextHandler(&logs, nil)))
		t.Cleanup(func() { slog.SetDefault(orig) })

		assert.ErrorContains(t, f.g.Run(context.Background()), "waagent deprovision exited 0 but "+filepath.Join(f.root, walinuxagentStateDir)+" is not empty")
		assert.NoDirExists(t, filepath.Join(f.root, walinuxagentStateDir, "WALinuxAgent-"+testWALinuxAgentVersion))
		assert.Equal(t, "ps -eo pid,ppid,etimes,unit,comm", f.cmds[len(f.cmds)-1])
		out := logs.String()
		assert.Regexp(t, fmt.Sprintf(`mtime=\S+ uid=%d size=4 mode=\S+ path=%s\n`, os.Getuid(), regexp.QuoteMeta(cert)), out)
		assert.Contains(t, out, "path="+filepath.Dir(depth3)+"\n")
		assert.NotContains(t, out, depth3, "the listing stops at depth 3")
	})

	t.Run("fails when the pinned agent cannot be downloaded", func(t *testing.T) {
		f := newImageModeFixture(t, "ID=azurelinux\n")
		f.ws.manifestVersion = "1.0.0"

		assert.Error(t, f.g.Run(context.Background()))
		assert.Empty(t, f.cmds, "a failed download must stop the build before any change")
		assert.NoFileExists(t, filepath.Join(f.root, "/opt/azure/vhd-install.complete"))
	})

	t.Run("fails image capture when log sanitization fails", func(t *testing.T) {
		f := newImageModeFixture(t, "ID=ubuntu\n")
		f.failCmd = "journalctl"

		assert.ErrorContains(t, f.g.Run(context.Background()), "generalize step SanitizeLogs")
	})
}

func TestSanitizeLogs(t *testing.T) {
	t.Run("empties active logs and removes rotations without touching unrelated files", func(t *testing.T) {
		f := newImageModeFixture(t, "ID=azurelinux\n")
		f.syslogUnits = "syslog-ng.service enabled enabled\n"
		logs := make(map[string]os.FileInfo)
		for _, name := range []string{"secure", "messages", "auth.log", "syslog", "wtmp", "btmp", "lastlog"} {
			for _, suffix := range []string{"", ".1", ".2.gz", "-20261113"} {
				path := writeUnderRoot(t, f.root, "/var/log/"+name+suffix, "build login")
				require.NoError(t, os.Chmod(path, 0o640))
				info, err := os.Stat(path)
				require.NoError(t, err)
				logs[path] = info
			}
		}
		kept := []string{
			writeUnderRoot(t, f.root, "/var/log/waagent.log", "keep"),
			writeUnderRoot(t, f.root, "/opt/azure/vhd-install.complete", "keep"),
			writeUnderRoot(t, f.root, "/var/log/messages-dir/child", "keep"),
			writeUnderRoot(t, f.root, "/run/log/journal/build-machine/system.journal", "keep"),
			writeUnderRoot(t, f.root, "/outside-log", "keep"),
		}
		link := filepath.Join(f.root, "/var/log/secure.link")
		require.NoError(t, os.Symlink(kept[len(kept)-1], link))
		for _, name := range []string{"system.journal", "system@old.journal", "user-1000.journal~"} {
			writeUnderRoot(t, f.root, "/var/log/journal/build-machine/"+name, "build login")
		}
		journalDir := filepath.Join(f.root, "/var/log/journal")
		beforeJournal, statErr := os.Stat(journalDir)
		require.NoError(t, statErr)
		run := f.g.execCmd
		f.g.execCmd = func(cmd *exec.Cmd) error {
			joined := strings.Join(cmd.Args, " ")
			switch {
			case joined == "systemctl mask --runtime --now syslog-ng.service":
				for path := range logs {
					content, err := os.ReadFile(path)
					require.NoError(t, err)
					assert.Equal(t, "build login", string(content), "stop writers before truncation")
				}
			case joined == "journalctl --relinquish-var":
				assert.FileExists(t, filepath.Join(journalDir, "build-machine/system.journal"))
			case strings.HasPrefix(joined, "mount --bind /dev/null "):
				content, err := os.ReadFile(cmd.Args[len(cmd.Args)-1])
				require.NoError(t, err)
				assert.Empty(t, content, "empty the disk file before covering it")
			}
			return run(cmd)
		}

		require.NoError(t, f.g.sanitizeLogs(context.Background(), nil))

		assert.Contains(t, f.cmds, "systemctl mask --runtime --now syslog-ng.service")
		for path, before := range logs {
			if strings.HasSuffix(path, ".1") || strings.HasSuffix(path, ".2.gz") || strings.HasSuffix(path, "-20261113") {
				assert.NoFileExists(t, path)
				continue
			}
			after, err := os.Stat(path)
			require.NoError(t, err)
			assert.Zero(t, after.Size(), path)
			assert.True(t, os.SameFile(before, after), path)
			assert.Equal(t, before.Mode(), after.Mode(), path)
			assert.Equal(t, fileUID(before), fileUID(after), path)
			assert.Contains(t, f.cmds, "mount --bind /dev/null "+path)
		}
		for _, path := range kept {
			content, err := os.ReadFile(path)
			require.NoError(t, err)
			assert.Equal(t, "keep", string(content))
		}
		target, err := os.Readlink(link)
		require.NoError(t, err)
		assert.Equal(t, kept[len(kept)-1], target)
		entries, err := os.ReadDir(journalDir)
		require.NoError(t, err)
		assert.Empty(t, entries)
		afterJournal, err := os.Stat(journalDir)
		require.NoError(t, err)
		assert.True(t, os.SameFile(beforeJournal, afterJournal))
		assert.Equal(t, beforeJournal.Mode(), afterJournal.Mode())
		assert.Len(t, f.cmds, 10, "discovery, runtime mask, journal switch, and seven active log mounts")
	})

	t.Run("tolerates journal-only images and missing log paths", func(t *testing.T) {
		f := newImageModeFixture(t, "ID=flatcar\n")

		require.NoError(t, f.g.sanitizeLogs(context.Background(), nil))

		assert.Equal(t, []string{
			"systemctl list-unit-files --no-legend --no-pager rsyslog.service syslog-ng.service syslog.socket",
			"journalctl --relinquish-var",
		}, f.cmds)
		assert.NoDirExists(t, filepath.Join(f.root, "/var/log"))
	})

	t.Run("does not follow a journal directory symlink", func(t *testing.T) {
		f := newImageModeFixture(t, "ID=ubuntu\n")
		kept := writeUnderRoot(t, f.root, "/outside-journal/system.journal", "keep")
		require.NoError(t, os.MkdirAll(filepath.Join(f.root, "/var/log"), 0o755))
		require.NoError(t, os.Symlink(filepath.Dir(kept), filepath.Join(f.root, "/var/log/journal")))

		assert.ErrorContains(t, f.g.sanitizeLogs(context.Background(), nil), "is not a directory")
		content, err := os.ReadFile(kept)
		require.NoError(t, err)
		assert.Equal(t, "keep", string(content))
	})

	for _, command := range []string{"systemctl list-unit-files", "systemctl mask", "journalctl", "mount"} {
		t.Run("fails closed on "+command+" failure", func(t *testing.T) {
			f := newImageModeFixture(t, "ID=ubuntu\n")
			f.syslogUnits = "rsyslog.service enabled enabled\n"
			f.failCmd = command
			log := writeUnderRoot(t, f.root, "/var/log/secure", "build login")

			assert.Error(t, f.g.sanitizeLogs(context.Background(), nil))
			assert.True(t, strings.HasPrefix(f.cmds[len(f.cmds)-1], command))
			if command != "mount" {
				content, err := os.ReadFile(log)
				require.NoError(t, err)
				assert.Equal(t, "build login", string(content))
			}
		})
	}

	t.Run("fails closed when a log cannot be truncated", func(t *testing.T) {
		if os.Geteuid() == 0 {
			t.Skip("root bypasses file permissions")
		}
		f := newImageModeFixture(t, "ID=azurelinux\n")
		log := writeUnderRoot(t, f.root, "/var/log/secure", "build login")
		require.NoError(t, os.Chmod(log, 0o400))

		assert.ErrorContains(t, f.g.sanitizeLogs(context.Background(), nil), "truncate log")
		assert.NotContains(t, f.cmds, "mount --bind /dev/null "+log)
	})

	t.Run("fails closed when the log directory cannot be read", func(t *testing.T) {
		if os.Geteuid() == 0 {
			t.Skip("root bypasses directory permissions")
		}
		f := newImageModeFixture(t, "ID=azurelinux\n")
		log := writeUnderRoot(t, f.root, "/var/log/secure", "build login")
		dir := filepath.Dir(log)
		require.NoError(t, os.Chmod(dir, 0o300))
		t.Cleanup(func() { _ = os.Chmod(dir, 0o755) })

		assert.ErrorContains(t, f.g.sanitizeLogs(context.Background(), nil), "read log directory")
	})

	t.Run("fails closed when a rotated log cannot be removed", func(t *testing.T) {
		if os.Geteuid() == 0 {
			t.Skip("root bypasses directory permissions")
		}
		f := newImageModeFixture(t, "ID=azurelinux\n")
		log := writeUnderRoot(t, f.root, "/var/log/secure.1", "build login")
		dir := filepath.Dir(log)
		require.NoError(t, os.Chmod(dir, 0o500))
		t.Cleanup(func() { _ = os.Chmod(dir, 0o755) })

		assert.ErrorContains(t, f.g.sanitizeLogs(context.Background(), nil), "remove rotated log")
		assert.FileExists(t, log)
	})
}

func TestRemoveBuildArtifactsNvPCR(t *testing.T) {
	root := t.TempDir()
	g := &Generalizer{rootDir: root}
	anchors := []string{
		writeUnderRoot(t, root, "/var/lib/systemd/nvpcr/nvpcr-anchor.cred", "x"),
		writeUnderRoot(t, root, "/run/systemd/nvpcr/nvpcr-anchor.cred", "x"),
		writeUnderRoot(t, root, "/boot/loader/credentials/nvpcr-anchor.abc.cred", "x"),
		writeUnderRoot(t, root, "/efi/loader/credentials/NVPCR-ANCHOR.def.cred", "x"),
	}
	target := writeUnderRoot(t, root, "/boot/target.cred", "x")
	link := filepath.Join(root, "/boot/loader/credentials/nvpcr-anchor.link.cred")
	require.NoError(t, os.Symlink(target, link))
	kept := []string{
		writeUnderRoot(t, root, "/boot/loader/credentials/other.cred", "x"),
		writeUnderRoot(t, root, "/boot/loader/credentials/sub/nvpcr-anchor.nested.cred", "x"),
		writeUnderRoot(t, root, "/var/lib/systemd/tpm2-srk-public-key.pem", "x"),
		target,
	}
	require.NoError(t, os.MkdirAll(filepath.Join(root, "/boot/loader/credentials/nvpcr-anchor.dir.cred"), 0o755))

	require.NoError(t, g.removeBuildArtifacts(context.Background(), nil))
	for _, p := range append(anchors, link) {
		assert.NoFileExists(t, p)
	}
	for _, p := range kept {
		assert.FileExists(t, p)
	}
	assert.DirExists(t, filepath.Join(root, "/boot/loader/credentials/nvpcr-anchor.dir.cred"))
	// A repeated run, with /boot/efi/loader/credentials missing, succeeds.
	require.NoError(t, g.removeBuildArtifacts(context.Background(), nil))

	// A failed credential-dir read propagates.
	require.NoError(t, os.Chmod(filepath.Join(root, "/boot/loader/credentials"), 0o000))
	t.Cleanup(func() { _ = os.Chmod(filepath.Join(root, "/boot/loader/credentials"), 0o755) })
	if os.Geteuid() != 0 {
		require.Error(t, g.removeBuildArtifacts(context.Background(), nil))
	}
}
