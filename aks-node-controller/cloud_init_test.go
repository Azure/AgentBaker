package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/Azure/agentbaker/aks-node-controller/config"
	"github.com/Azure/agentbaker/aks-node-controller/helpers"
	"github.com/stretchr/testify/require"
)

func TestNBCCloudInitializationSettings(t *testing.T) {
	dir := t.TempDir()
	nbcPath := filepath.Join(dir, "nbc.sh")

	t.Run("preserves shell-quoted values", func(t *testing.T) {
		nbc := nbcCloudInitGuard + `
 REPO_DEPOT_ENDPOINT='https://nbc/'"'"'$(touch nope)' LOCATION='usnat test' "${INIT_AKS_CLOUD_FILEPATH}";
fi;
LOCATION='usnat test' /usr/bin/nohup /bin/bash
`
		require.NoError(t, os.WriteFile(nbcPath, []byte(nbc), 0600))
		location, endpoint, supported, err := nbcCloudInitializationSettings(nbcPath)
		require.NoError(t, err)
		require.True(t, supported)
		require.Equal(t, "usnat test", location)
		require.Equal(t, "https://nbc/'$(touch nope)", endpoint)
	})
	t.Run("older NBC retains old ordering", func(t *testing.T) {
		require.NoError(t, os.WriteFile(nbcPath, []byte(`REPO_DEPOT_ENDPOINT="https://old" LOCATION=old "${INIT_AKS_CLOUD_FILEPATH}";`), 0600))
		_, _, supported, err := nbcCloudInitializationSettings(nbcPath)
		require.NoError(t, err)
		require.False(t, supported)
	})
	t.Run("empty settings are passed through", func(t *testing.T) {
		require.NoError(t, os.WriteFile(nbcPath, []byte(nbcCloudInitGuard+` REPO_DEPOT_ENDPOINT='' LOCATION='' "${INIT_AKS_CLOUD_FILEPATH}"; fi; LOCATION=''`), 0600))
		location, endpoint, supported, err := nbcCloudInitializationSettings(nbcPath)
		require.NoError(t, err)
		require.True(t, supported)
		require.Empty(t, location)
		require.Empty(t, endpoint)
	})
	t.Run("missing settings fail", func(t *testing.T) {
		require.NoError(t, os.WriteFile(nbcPath, []byte(nbcCloudInitGuard+` LOCATION='usnat'`), 0600))
		_, _, _, err := nbcCloudInitializationSettings(nbcPath)
		require.ErrorContains(t, err, "missing cloud initialization settings")
	})
	t.Run("directory fails", func(t *testing.T) {
		_, _, _, err := nbcCloudInitializationSettings(dir)
		require.ErrorContains(t, err, "regular file")
	})
}

func TestNativeCloudInitConfig(t *testing.T) {
	dir := t.TempDir()
	write := func(name, content string) string {
		path := filepath.Join(dir, name)
		require.NoError(t, os.WriteFile(path, []byte(content), 0600))
		return path
	}

	t.Run("custom cloud", func(t *testing.T) {
		config, err := nativeCloudInitConfig(write("custom.json", `{
			"cluster_config":{"location":"config-region"},
			"custom_cloud_config":{"custom_cloud_env_name":"AKSCustom","repo_depot_endpoint":"https://config"},
			"cse_timeout":1800
		}`))
		require.NoError(t, err)
		require.Equal(t, cloudInitConfig{Location: "config-region", RepoDepotEndpoint: "https://config", Timeout: 30 * time.Minute}, config)
	})
	t.Run("non-custom cloud ignores endpoint and uses the default timeout", func(t *testing.T) {
		config, err := nativeCloudInitConfig(write("public.json", `{
			"clusterConfig":{"location":"eastus"},
			"customCloudConfig":{"customCloudEnvName":"public","repoDepotEndpoint":"https://ignored"}
		}`))
		require.NoError(t, err)
		require.Equal(t, cloudInitConfig{Location: "eastus", Timeout: 15 * time.Minute}, config)
	})
	t.Run("invalid config fails", func(t *testing.T) {
		_, err := nativeCloudInitConfig(write("invalid.json", `{"cluster_config":{"location":{}}}`))
		require.ErrorContains(t, err, "decode provision config")
	})
	t.Run("missing inputs fail", func(t *testing.T) {
		_, err := nativeCloudInitConfig("")
		require.ErrorContains(t, err, "--provision-config or --nbc-cmd is required")
		_, err = nativeCloudInitConfig(filepath.Join(dir, "missing.json"))
		require.ErrorContains(t, err, "read provision config")
	})
}

func TestInitializeCloudHandoff(t *testing.T) {
	dir := t.TempDir()
	configPath := filepath.Join(dir, "config.json")
	nbcPath := filepath.Join(dir, "nbc.sh")
	markerPath := filepath.Join(dir, "run", "init-aks-cloud.done")
	require.NoError(t, os.WriteFile(configPath, []byte(`{
		"cluster_config":{"location":"usnat"},
		"custom_cloud_config":{"custom_cloud_env_name":"AKSCustom","repo_depot_endpoint":"https://repo"}
	}`), 0600))
	require.NoError(t, os.WriteFile(nbcPath, []byte(nbcCloudInitGuard+` REPO_DEPOT_ENDPOINT='https://nbc' LOCATION='usgov' "${INIT_AKS_CLOUD_FILEPATH}"; fi;`), 0600))
	featuresPath := filepath.Join(dir, "enabled_features.sh")
	require.NoError(t, os.WriteFile(featuresPath, []byte("ENABLE_PROVISIONING_HOTFIX=true\n"+nativeCloudInitFeature+"=true\n"), 0600))
	noShell := func(*exec.Cmd) error { t.Fatal("unexpected shell initialization"); return nil }
	noNative := func(context.Context, cloudInitConfig) error { t.Fatal("unexpected native initialization"); return nil }

	t.Run("enabled config initializes natively without the shell and creates marker", func(t *testing.T) {
		var got cloudInitConfig
		app := &App{cmdRun: noShell, initializeNativeCloud: func(_ context.Context, config cloudInitConfig) error {
			require.NoFileExists(t, markerPath)
			got = config
			return nil
		}}
		require.NoError(t, app.initializeCloud(t.Context(), ProvisionFlags{ProvisionConfig: configPath}, "/initializer", markerPath, featuresPath))
		require.Equal(t, cloudInitConfig{Location: "usnat", RepoDepotEndpoint: "https://repo", Timeout: 15 * time.Minute}, got)
		content, err := os.ReadFile(markerPath)
		require.NoError(t, err)
		require.Empty(t, content)
		require.NoError(t, os.Remove(markerPath))
	})
	t.Run("config runs the shell and creates marker unless native initialization is enabled", func(t *testing.T) {
		app := &App{initializeNativeCloud: noNative, cmdRun: func(cmd *exec.Cmd) error {
			env := envSliceToMap(cmd.Env)
			require.Equal(t, "usnat", env["LOCATION"])
			require.Equal(t, "https://repo", env["REPO_DEPOT_ENDPOINT"])
			require.NoFileExists(t, markerPath)
			return nil
		}}
		require.NoError(t, app.initializeCloud(t.Context(), ProvisionFlags{ProvisionConfig: configPath}, "/initializer", markerPath, filepath.Join(dir, "missing_features.sh")))
		require.FileExists(t, markerPath)
		require.NoError(t, os.Remove(markerPath))
	})
	t.Run("unsupported native OS runs the shell and creates marker", func(t *testing.T) {
		shellRuns := 0
		app := &App{
			initializeNativeCloud: func(context.Context, cloudInitConfig) error {
				return fmt.Errorf("%w %q", errUnsupportedCloudOS, "mariner")
			},
			cmdRun: func(cmd *exec.Cmd) error {
				shellRuns++
				env := envSliceToMap(cmd.Env)
				require.Equal(t, "/initializer", cmd.Path)
				require.Equal(t, "usnat", env["LOCATION"])
				require.Equal(t, "https://repo", env["REPO_DEPOT_ENDPOINT"])
				require.NoFileExists(t, markerPath)
				return nil
			},
		}
		require.NoError(t, app.initializeCloud(t.Context(), ProvisionFlags{ProvisionConfig: configPath}, "/initializer", markerPath, featuresPath))
		require.Equal(t, 1, shellRuns)
		require.FileExists(t, markerPath)
		require.NoError(t, os.Remove(markerPath))
	})
	t.Run("native initialization without a marker removes only its refresh job", func(t *testing.T) {
		blocker := filepath.Join(dir, "native-marker-blocker")
		require.NoError(t, os.WriteFile(blocker, nil, 0600))
		for _, tc := range []struct {
			name, marker string
			canceled     bool
			err          error
		}{
			// Removal must not depend on the initialization context.
			{"canceled native initialization", markerPath, true, context.Canceled},
			{"marker failure", filepath.Join(blocker, "done"), false, nil},
		} {
			t.Run(tc.name, func(t *testing.T) {
				ctx := t.Context()
				if tc.canceled {
					var cancel context.CancelFunc
					ctx, cancel = context.WithCancel(ctx)
					cancel()
				}
				cron := "5 2 * * * /usr/bin/keep-me\n" +
					"0 19 * * * PATH=/usr/bin \"" + vhdBinaryPath + "\" refresh-cloud-certificates --location=usnat\n"
				app := &App{cmdRun: fakeCrontab(t, &cron), initializeNativeCloud: func(ctx context.Context, _ cloudInitConfig) error {
					return ctx.Err()
				}}
				require.Equal(t, tc.err, app.initializeCloud(ctx, ProvisionFlags{ProvisionConfig: configPath}, "/initializer", tc.marker, featuresPath))
				require.NoFileExists(t, tc.marker)
				require.Equal(t, "5 2 * * * /usr/bin/keep-me\n", cron)
			})
		}
	})
	t.Run("NBC takes precedence, passes settings and creates marker", func(t *testing.T) {
		app := &App{initializeNativeCloud: noNative, cmdRun: func(cmd *exec.Cmd) error {
			env := envSliceToMap(cmd.Env)
			require.Equal(t, "usgov", env["LOCATION"])
			require.Equal(t, "https://nbc", env["REPO_DEPOT_ENDPOINT"])
			require.NoFileExists(t, markerPath)
			return nil
		}}
		require.NoError(t, app.initializeCloud(t.Context(), ProvisionFlags{ProvisionConfig: configPath, NBCCmd: nbcPath}, "/initializer", markerPath, featuresPath))
		content, err := os.ReadFile(markerPath)
		require.NoError(t, err)
		require.Empty(t, content)
		require.NoError(t, os.Remove(markerPath))
	})
	t.Run("NBC failure does not create marker", func(t *testing.T) {
		app := &App{cmdRun: func(*exec.Cmd) error { return errors.New("initializer failed") }}
		require.ErrorContains(t, app.initializeCloud(t.Context(), ProvisionFlags{NBCCmd: nbcPath}, "/initializer", markerPath, featuresPath), "initializer failed")
		require.NoFileExists(t, markerPath)
	})
	t.Run("missing NBC initializer fails without a marker", func(t *testing.T) {
		app := &App{cmdRun: cmdRunner}
		require.ErrorContains(t, app.initializeCloud(t.Context(), ProvisionFlags{NBCCmd: nbcPath}, filepath.Join(dir, "missing"), markerPath, featuresPath), "initialize cloud")
		require.NoFileExists(t, markerPath)
	})
	t.Run("marker failure does not invalidate successful NBC initialization", func(t *testing.T) {
		blocker := filepath.Join(dir, "not-a-directory")
		require.NoError(t, os.WriteFile(blocker, nil, 0600))
		app := &App{cmdRun: func(*exec.Cmd) error { return nil }}
		require.NoError(t, app.initializeCloud(t.Context(), ProvisionFlags{NBCCmd: nbcPath}, "/initializer", filepath.Join(blocker, "done"), featuresPath))
	})
	t.Run("old NBC does not run initializer or create marker", func(t *testing.T) {
		path := filepath.Join(dir, "old.sh")
		require.NoError(t, os.WriteFile(path, []byte("LOCATION=usnat"), 0600))
		app := &App{cmdRun: noShell, initializeNativeCloud: noNative}
		require.NoError(t, app.initializeCloud(t.Context(), ProvisionFlags{ProvisionConfig: configPath, NBCCmd: path}, "/initializer", markerPath, featuresPath))
		require.NoFileExists(t, markerPath)
	})
}

func TestInitializeCloudExecutesWithLiteralNBCSettings(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("requires a POSIX shell")
	}
	dir := t.TempDir()
	nbcPath := filepath.Join(dir, "nbc.sh")
	scriptPath := filepath.Join(dir, "init.sh")
	resultPath := filepath.Join(dir, "result")
	markerPath := filepath.Join(dir, "run", "done")
	nbc := nbcCloudInitGuard + ` REPO_DEPOT_ENDPOINT='https://repo/'"'"'$(touch nope)' LOCATION='usnat' "${INIT_AKS_CLOUD_FILEPATH}"; fi; LOCATION='usnat'`
	require.NoError(t, os.WriteFile(nbcPath, []byte(nbc), 0600))
	require.NoError(t, os.WriteFile(scriptPath, []byte("#!/bin/sh\nprintf '%s\\n%s\\n' \"$LOCATION\" \"$REPO_DEPOT_ENDPOINT\" > \"$RESULT\"\n"), 0700))
	t.Setenv("RESULT", resultPath)
	app := &App{cmdRun: cmdRunner}
	require.NoError(t, app.initializeCloud(context.Background(), ProvisionFlags{NBCCmd: nbcPath}, scriptPath, markerPath, ""))
	result, err := os.ReadFile(resultPath)
	require.NoError(t, err)
	require.Equal(t, "usnat\nhttps://repo/'$(touch nope)\n", string(result))
	_, err = os.Stat(markerPath)
	require.NoError(t, err)
}

func TestNativeCloudInitEnabled(t *testing.T) {
	dir := t.TempDir()
	for _, tc := range []struct {
		name, content string
		enabled       bool
	}{
		{"enabled among other features", "ENABLE_PROVISIONING_HOTFIX=true\n" + nativeCloudInitFeature + "=true", true},
		{"only the literal true enables", nativeCloudInitFeature + "=TRUE\n", false},
		{"comment", "#" + nativeCloudInitFeature + "=true\n", false},
		{"last entry wins", nativeCloudInitFeature + "=true\n" + nativeCloudInitFeature + "=false\n", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			path := filepath.Join(dir, "enabled_features.sh")
			require.NoError(t, os.WriteFile(path, []byte(tc.content), 0600))
			require.Equal(t, tc.enabled, nativeCloudInitEnabled(path))
		})
	}
	t.Run("missing or unreadable file disables", func(t *testing.T) {
		require.False(t, nativeCloudInitEnabled(filepath.Join(dir, "missing.sh")))
		require.False(t, nativeCloudInitEnabled(dir))
	})
}

func TestCloudInitializationCertificateModes(t *testing.T) {
	cert := cloudTestCertificate(t)
	for _, osCase := range []struct{ name, release, trustDir, update string }{
		{"Ubuntu", cloudTestUbuntu, "/usr/local/share/ca-certificates", "update-ca-certificates"},
		{"AzureLinux", "ID=azurelinux\n", "/etc/pki/ca-trust/source/anchors", "update-ca-trust"},
		{"Flatcar", "ID=flatcar\n", "/etc/ssl/certs", "update-ca-certificates"},
		{"ACL", "ID=azurecontainerlinux\n", "/etc/pki/ca-trust/source/anchors", "update-ca-trust"},
	} {
		for _, mode := range []struct {
			name, location, optIn string
			eligible              bool
		}{
			{"not opted in", "westus2", `{"IsOptedInForRootCerts":false}`, false},
			{"rcv1p", "westus2", `{"IsOptedInForRootCerts":true}`, true},
			{"legacy", " US NAT East ", "not used", true},
		} {
			t.Run(osCase.name+"/"+mode.name, func(t *testing.T) {
				c := newTestCloudInitializer(t, osCase.release)
				requests := serveCloudTestResponses(t, c, cert, mode.optIn)
				var commands []string
				run := c.run
				c.run = func(cmd *exec.Cmd) error {
					commands = append(commands, strings.Join(cmd.Args, " "))
					return run(cmd)
				}
				err := c.initialize(t.Context(), cloudInitConfig{Location: mode.location, Timeout: time.Minute})
				require.NoError(t, err)
				if !mode.eligible {
					require.Empty(t, commands)
					require.Len(t, requests, 1)
					return
				}
				require.Equal(t, osCase.update, commands[0])
				filename := "root.crt"
				if osCase.name == "Flatcar" {
					filename = "root.pem"
				}
				got, err := os.ReadFile(c.path(filepath.Join(osCase.trustDir, filename)))
				require.NoError(t, err)
				want := cert
				if mode.name == "legacy" {
					want = []byte(strings.TrimSuffix(string(cert), "\n") + "\r\n")
				}
				require.Equal(t, want, got)
				assertCloudSchedule(t, c, osCase.name, commands)
				if mode.name == "legacy" {
					require.Len(t, requests, 1)
				} else {
					require.Len(t, requests, 5)
				}
			})
		}
	}
}

func TestCloudCertificateOptInNonTrueResponsesSkip(t *testing.T) {
	c := newTestCloudInitializer(t, cloudTestUbuntu)
	requests := serveCloudTestResponses(t, c, nil, `{"IsOptedInForRootCerts":false}`)
	c.run = func(*exec.Cmd) error {
		t.Fatal("must not update trust or schedules without explicit opt-in")
		return nil
	}
	require.NoError(t, c.initialize(t.Context(), cloudInitConfig{Location: "westus2", Timeout: time.Minute}))
	require.Len(t, requests, 1)
	require.Equal(t, []string{
		"rcv1p.certEndpointMode", "rcv1p.isOptedIn", "rcv1p.notOptedIn", "CloudRepositoryInitialization", "CloudInitialization",
	}, cloudEventTasks(c))
	events := c.eventLogger.Events()
	require.Equal(t, string(helpers.EventLevelInformational), events[len(events)-1].EventLevel)
}

func TestCloudLegacyCertificateResponseBehavior(t *testing.T) {
	for _, tc := range []struct {
		name, response string
		wantError      bool
	}{
		{"empty array", `{"Certificates":[]}`, false},
		{"non-crt file", `{"Certificates":[{"Name":"root.txt","CertBody":"payload"}]}`, false},
		{"empty body", `{"Certificates":[{"Name":"root.cer","CertBody":""}]}`, false},
		{"trust update failure", `{"Certificates":[{"Name":"root.cer","CertBody":"certificate payload"}]}`, false},
		{"invalid name", `{"Certificates":[{"Name":"../root.crt"}]}`, false},
		{"non-string name", `{"Certificates":[{"Name":123}]}`, false},
		{"missing array", `{}`, true},
		{"null array", `{"Certificates":null}`, true},
		{"missing body", `{"Certificates":[{"Name":"root.cer"}]}`, true},
		{"null body", `{"Certificates":[{"Name":"root.cer","CertBody":null}]}`, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := newTestCloudInitializer(t, "ID=azurelinux\n")
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				_, _ = io.WriteString(w, tc.response)
			}))
			defer server.Close()
			c.wireEndpoint = server.URL
			var commands []string
			c.run = func(cmd *exec.Cmd) error {
				commands = append(commands, cmd.Args[0])
				if cmd.Args[0] == "update-ca-trust" {
					return errors.New("trust store update failed")
				}
				return nil
			}
			err := c.initialize(t.Context(), cloudInitConfig{Location: "usnateast", Timeout: time.Minute})
			if tc.wantError {
				require.Error(t, err)
				require.Empty(t, commands)
			} else {
				require.NoError(t, err)
				require.Contains(t, commands, "crontab")
			}
		})
	}
}

func TestCloudLegacyCertificateCacheWriteFailureStopsInitialization(t *testing.T) {
	c := newTestCloudInitializer(t, "ID=azurelinux\n")
	serveCloudTestResponses(t, c, cloudTestCertificate(t), "not used")
	require.NoError(t, c.writeFile("/root/AzureCACertificates/root.crt/keep", []byte("keep")))
	c.run = func(*exec.Cmd) error {
		t.Fatal("must not install certificates or schedules after a cache write failure")
		return nil
	}
	err := c.initialize(t.Context(), cloudInitConfig{Location: "usnateast", Timeout: time.Minute})
	require.ErrorContains(t, err, "cache legacy Azure cloud certificate")
}

func TestCloudInitializationHonorsConfiguredTimeout(t *testing.T) {
	c := newTestCloudInitializer(t, cloudTestUbuntu)
	server := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		<-r.Context().Done()
	}))
	defer server.Close()
	c.wireEndpoint = server.URL
	start := time.Now()
	err := c.initialize(t.Context(), cloudInitConfig{Location: "westus2", Timeout: 25 * time.Millisecond})
	require.ErrorIs(t, err, context.DeadlineExceeded)
	require.Less(t, time.Since(start), time.Second)
}

func TestCloudInitializationStopsOnTrustStoreFailure(t *testing.T) {
	c := newTestCloudInitializer(t, "ID=azurelinux\n")
	serveCloudTestResponses(t, c, cloudTestCertificate(t), `{"IsOptedInForRootCerts":true}`)
	c.run = func(cmd *exec.Cmd) error {
		switch cmd.Args[0] {
		case "update-ca-trust":
			return errors.New("host operation failed")
		case "dnf", "crontab":
			t.Fatalf("unexpected command after the trust store failure: %s", cmd)
		}
		return nil
	}
	err := c.initialize(t.Context(), cloudInitConfig{
		Location: "westus2", RepoDepotEndpoint: "https://repo.example/ubuntu", Timeout: time.Minute,
	})
	require.ErrorContains(t, err, "host operation failed")
}

func TestCloudInitializationWithoutLocationUsesRCV1P(t *testing.T) {
	// Like init-aks-cloud.sh, an empty location selects RCV1P, and the refresh schedule keeps it.
	c := newTestCloudInitializer(t, cloudTestUbuntu)
	requests := serveCloudTestResponses(t, c, cloudTestCertificate(t), `{"IsOptedInForRootCerts":true}`)
	cron := ""
	crontab := fakeCrontab(t, &cron)
	run := c.run
	c.run = func(cmd *exec.Cmd) error {
		if cmd.Args[0] == "crontab" {
			return crontab(cmd)
		}
		return run(cmd)
	}
	require.NoError(t, c.initialize(t.Context(), cloudInitConfig{Location: " \t", Timeout: time.Minute}))
	require.Equal(t, "/acms/isOptedInForRootCerts?", <-requests)
	require.FileExists(t, c.path("/usr/local/share/ca-certificates/root.crt"))
	require.Contains(t, cron, "refresh-cloud-certificates --location=\n")
}

func TestCloudInitializationSchedulesRefreshAfterRepositories(t *testing.T) {
	t.Run("success", func(t *testing.T) {
		c := newTestCloudInitializer(t, cloudTestUbuntu)
		serveCloudTestResponses(t, c, cloudTestCertificate(t), `{"IsOptedInForRootCerts":true}`)
		run := c.run
		var commands []string
		c.run = func(cmd *exec.Cmd) error {
			commands = append(commands, cmd.Args[0])
			return run(cmd)
		}
		require.NoError(t, c.initialize(t.Context(), cloudInitConfig{
			Location: "westus2", RepoDepotEndpoint: c.wireEndpoint, Timeout: time.Minute,
		}))
		cache := slices.Index(commands, "apt-get")
		schedule := slices.Index(commands, "crontab")
		require.NotEqual(t, -1, cache)
		require.Greater(t, schedule, cache)
	})
	t.Run("repository failure leaves no schedule", func(t *testing.T) {
		c := newTestCloudInitializer(t, cloudTestUbuntu)
		serveCloudTestResponses(t, c, cloudTestCertificate(t), `{"IsOptedInForRootCerts":true}`)
		run := c.run
		c.run = func(cmd *exec.Cmd) error {
			require.NotEqual(t, "crontab", cmd.Args[0], "a failed initialization must not leave a refresh schedule behind")
			return run(cmd)
		}
		err := c.initialize(t.Context(), cloudInitConfig{
			Location: "westus2", RepoDepotEndpoint: "not-a-url", Timeout: time.Minute,
		})
		require.ErrorContains(t, err, "invalid RepoDepot endpoint")
	})
}

func TestCloudInitializationContinuesAfterCronFailures(t *testing.T) {
	for _, failedArg := range []string{"-l", "-"} {
		t.Run(failedArg, func(t *testing.T) {
			c := newTestCloudInitializer(t, cloudTestUbuntu)
			serveCloudTestResponses(t, c, cloudTestCertificate(t), `{"IsOptedInForRootCerts":true}`)
			run := c.run
			writes, cacheUpdates := 0, 0
			c.run = func(cmd *exec.Cmd) error {
				if cmd.Args[0] == "crontab" {
					if cmd.Args[1] == "-" {
						writes++
					}
					if cmd.Args[1] == failedArg {
						return errors.New("crontab operation failed")
					}
				}
				if cmd.Args[0] == "apt-get" {
					cacheUpdates++
				}
				return run(cmd)
			}
			require.NoError(t, c.initialize(t.Context(), cloudInitConfig{
				Location: "westus2", RepoDepotEndpoint: c.wireEndpoint, Timeout: time.Minute,
			}))
			if failedArg == "-l" {
				require.Zero(t, writes)
			} else {
				require.Equal(t, 1, writes)
			}
			require.Equal(t, 1, cacheUpdates)
		})
	}
}

func TestCloudInitializationContinuesAfterCacheFailures(t *testing.T) {
	for _, tc := range []struct{ id, release, command string }{
		{config.OSReleaseIDUbuntu, cloudTestUbuntu, "apt-get"},
		{config.OSReleaseIDAzureLinux, "ID=azurelinux\n", "dnf"},
	} {
		t.Run(tc.id, func(t *testing.T) {
			c := newTestCloudInitializer(t, tc.release)
			serveCloudTestResponses(t, c, cloudTestCertificate(t), `{"IsOptedInForRootCerts":true}`)
			run := c.run
			attempts, schedules := 0, 0
			c.run = func(cmd *exec.Cmd) error {
				switch cmd.Args[0] {
				case tc.command:
					attempts++
					return errors.New("cache refresh failed")
				case "crontab":
					schedules++
				}
				return run(cmd)
			}
			require.NoError(t, c.initialize(t.Context(), cloudInitConfig{
				Location: "westus2", RepoDepotEndpoint: c.wireEndpoint, Timeout: time.Minute,
			}))
			require.Equal(t, cloudRequestAttempts, attempts)
			require.NotZero(t, schedules, "cache refresh failures must not skip the refresh schedule")
			levels := make(map[string]string)
			for _, event := range c.eventLogger.Events() {
				levels[event.TaskName] = event.EventLevel
			}
			require.Equal(t, "Error", levels["AKS.AKSNodeController.CloudRepositoryInitialization"])
			require.Equal(t, "Informational", levels["AKS.AKSNodeController.CloudInitialization"])
		})
	}
}

func TestCloudInitializationCacheCancellationStopsInitialization(t *testing.T) {
	c := newTestCloudInitializer(t, "ID=azurelinux\n")
	serveCloudTestResponses(t, c, nil, `{"IsOptedInForRootCerts":false}`)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	c.run = func(cmd *exec.Cmd) error {
		require.Equal(t, "dnf", cmd.Args[0])
		cancel()
		return ctx.Err()
	}
	err := c.initialize(ctx, cloudInitConfig{Location: "westus2", RepoDepotEndpoint: c.wireEndpoint, Timeout: time.Minute})
	require.ErrorIs(t, err, context.Canceled)
}
