package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func testHotfixRule() hotfixRule {
	return hotfixRule{
		SourceVersions: hotfixSourceVersions{
			MinInclusive: "202612.10.0",
			MaxExclusive: "202612.20.0",
		},
		TargetANCVersion: "202612.20.1",
	}
}

func TestHotfixRuleWireContract(t *testing.T) {
	payload := `{"hotfix_rules":[{"source_versions":{"min_inclusive":"202612.10.0","max_exclusive":"202612.20.0"},"target_anc_version":"202612.20.1"}]}`
	current, err := parseHotfixConfig([]byte(payload))
	require.NoError(t, err)
	rules, err := current.rules()
	require.NoError(t, err)
	assert.Equal(t, []hotfixRule{testHotfixRule()}, rules)
	encoded, err := json.Marshal(current)
	require.NoError(t, err)
	assert.JSONEq(t, payload, string(encoded))

	target, err := selectHotfixRuleVersion(rules, "202612.10.0")
	require.NoError(t, err)
	assert.Equal(t, "202612.20.1", target)
	_, err = parseHotfixConfig([]byte(strings.Replace(payload, `"hotfix_rules"`, `"hotfixes"`, 1)))
	require.Error(t, err, "the legacy hotfixes field must remain a map")
	legacy, err := parseHotfixConfig([]byte(`{"version":"202612.10.2","scripts_version":"202612.10.3","hotfixes":{"202612.10":"202612.10.1"}}`))
	require.NoError(t, err)
	assert.Equal(t, "202612.10.1", legacy.resolveVersion("202612.10.0"))
	assert.Equal(t, "202612.10.3", legacy.ScriptsVersion)
	assert.Equal(t, "202612.10.2", legacy.Version)
}

func TestHotfixRuleValidation(t *testing.T) {
	tests := []struct {
		name   string
		change func(*hotfixRule)
		err    string
	}{
		{"missing target", func(r *hotfixRule) { r.TargetANCVersion = "" }, "target_anc_version"},
		{"missing source", func(r *hotfixRule) { r.SourceVersions = hotfixSourceVersions{} }, "requires exact or both"},
		{"missing lower bound", func(r *hotfixRule) { r.SourceVersions.MinInclusive = "" }, "requires exact or both"},
		{"missing upper bound", func(r *hotfixRule) { r.SourceVersions.MaxExclusive = "" }, "requires exact or both"},
		{"exact with range", func(r *hotfixRule) { r.SourceVersions.Exact = "202612.10.0" }, "not both"},
		{"exact with lower bound", func(r *hotfixRule) {
			r.SourceVersions = hotfixSourceVersions{Exact: "202612.10.0", MinInclusive: "202612.10.0"}
		}, "not both"},
		{"exact with upper bound", func(r *hotfixRule) {
			r.SourceVersions = hotfixSourceVersions{Exact: "202612.10.0", MaxExclusive: "202612.20.0"}
		}, "not both"},
		{"equal bounds", func(r *hotfixRule) { r.SourceVersions.MaxExclusive = "202612.10.0" }, "less than"},
		{"reversed bounds", func(r *hotfixRule) { r.SourceVersions.MaxExclusive = "202612.09.0" }, "less than"},
		{"range below floor", func(r *hotfixRule) { r.SourceVersions.MinInclusive = "202612.09.1" }, "below support floor"},
		{"exact below floor", func(r *hotfixRule) {
			r.SourceVersions = hotfixSourceVersions{Exact: "202612.09.1"}
		}, "below support floor"},
		{"target below floor", func(r *hotfixRule) { r.TargetANCVersion = "202612.09.1" }, "below support floor"},
		{"malformed lower bound", func(r *hotfixRule) { r.SourceVersions.MinInclusive = "dev" }, "source_versions"},
		{"malformed upper bound", func(r *hotfixRule) { r.SourceVersions.MaxExclusive = "202612.20" }, "source_versions"},
		{"malformed exact", func(r *hotfixRule) {
			r.SourceVersions = hotfixSourceVersions{Exact: "202612.10.0-beta"}
		}, "source_versions"},
		{"target equal to source", func(r *hotfixRule) {
			r.SourceVersions = hotfixSourceVersions{Exact: r.TargetANCVersion}
		}, ""},
		{"target older than source", func(r *hotfixRule) { r.TargetANCVersion = "202612.10.0" }, ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			rule := testHotfixRule()
			tt.change(&rule)
			err := validateHotfixRules([]hotfixRule{rule})
			if tt.err == "" {
				require.NoError(t, err)
			} else {
				require.ErrorContains(t, err, tt.err)
				assert.Contains(t, err.Error(), "hotfix_rules[0]")
			}
		})
	}
	require.NoError(t, validateHotfixRules(nil))
	require.NoError(t, validateHotfixRules([]hotfixRule{}))
}

func TestHotfixRuleVersionSyntax(t *testing.T) {
	for _, value := range []string{
		"", "dev", "202612.10", "202612.10.0.1", "v202612.10.0",
		"202612.10.0-beta", "202612.10.0+build", " 202612.10.0",
		"202612.10.0 ", "202612.10.-1", "202612.10.01", "202612.1.0",
		"202613.10.0", "202612.00.0", "202611.31.0", "202702.29.0",
		"202612.10.18446744073709551616",
	} {
		t.Run(value, func(t *testing.T) {
			_, err := parseHotfixRuleVersion(value)
			require.Error(t, err)
		})
	}
	for _, value := range []string{"202612.01.0", "202612.10.123", "202802.29.0"} {
		_, err := parseHotfixRuleVersion(value)
		require.NoError(t, err)
	}
}

func TestHotfixRuleVersionMatching(t *testing.T) {
	for _, exact := range []bool{false, true} {
		rule := testHotfixRule()
		if exact {
			rule.SourceVersions = hotfixSourceVersions{Exact: "202612.10.1"}
		}
		validated, err := validateHotfixRule(rule)
		require.NoError(t, err)
		for _, value := range []string{
			"202612.09.9", "202612.10.0", "202612.10.1", "202612.10.2",
			"202612.19.99", "202612.20.0", "202612.20.1",
		} {
			version, err := parseHotfixRuleVersion(value)
			require.NoError(t, err)
			want := value == "202612.10.1"
			if !exact {
				want = strings.HasPrefix(value, "202612.10.") || value == "202612.19.99"
			}
			assert.Equal(t, want, validated.containsVersion(version), "exact=%v source=%s", exact, value)
		}
	}
}

func TestHotfixRuleOverlap(t *testing.T) {
	tests := []struct {
		name    string
		change  func(*hotfixRule)
		wantErr string
	}{
		{"identical selectors and targets", func(r *hotfixRule) {}, "overlap"},
		{"identical selectors different targets", func(r *hotfixRule) { r.TargetANCVersion = "202612.21.1" }, "overlap"},
		{"nested range", func(r *hotfixRule) {
			r.SourceVersions.MinInclusive = "202612.12.0"
			r.SourceVersions.MaxExclusive = "202612.15.0"
		}, "overlap"},
		{"partial overlap", func(r *hotfixRule) {
			r.SourceVersions.MinInclusive = "202612.19.1"
			r.SourceVersions.MaxExclusive = "202612.21.0"
		}, "overlap"},
		{"exact at lower boundary", func(r *hotfixRule) { r.SourceVersions = hotfixSourceVersions{Exact: "202612.10.0"} }, "overlap"},
		{"exact inside range", func(r *hotfixRule) { r.SourceVersions = hotfixSourceVersions{Exact: "202612.19.0"} }, "overlap"},
		{"exact at upper boundary", func(r *hotfixRule) { r.SourceVersions = hotfixSourceVersions{Exact: "202612.20.0"} }, ""},
		{"adjacent range", func(r *hotfixRule) {
			r.SourceVersions.MinInclusive = "202612.20.0"
			r.SourceVersions.MaxExclusive = "202612.21.0"
		}, ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			first, second := testHotfixRule(), testHotfixRule()
			tt.change(&second)
			for _, rules := range [][]hotfixRule{{first, second}, {second, first}} {
				err := validateHotfixRules(rules)
				if tt.wantErr == "" {
					require.NoError(t, err)
				} else {
					require.ErrorContains(t, err, tt.wantErr)
					assert.Contains(t, err.Error(), "source_versions=")
					assert.Contains(t, err.Error(), "target_anc_version=")
				}
			}
		})
	}

	first, second := testHotfixRule(), testHotfixRule()
	first.SourceVersions = hotfixSourceVersions{Exact: "202612.10.0"}
	second.SourceVersions = first.SourceVersions
	require.ErrorContains(t, validateHotfixRules([]hotfixRule{first, second}), "overlap")
	second.SourceVersions = hotfixSourceVersions{Exact: "202612.10.1"}
	require.NoError(t, validateHotfixRules([]hotfixRule{first, second}))
}

func testRuleConsumerApp(t *testing.T, source string) *App {
	t.Helper()
	dir := t.TempDir()
	app := NewTestApp(t, TestAppConfig{}).App
	app.vhdBinaryPath = filepath.Join(dir, "aks-node-controller")
	app.hotfixBinaryPath = filepath.Join(dir, "aks-node-controller-hotfix")
	app.pkgBinaryPath = filepath.Join(dir, "package-anc")
	app.hotfixVersionPath = filepath.Join(dir, "hotfix.json")
	app.osReleasePath = filepath.Join(dir, "os-release")
	app.aptSourcesDir = filepath.Join(dir, "sources")
	app.goArch = "amd64"
	require.NoError(t, os.WriteFile(app.vhdPath(), []byte("baked binary"), 0o755))
	require.NoError(t, os.WriteFile(app.osReleasePath, []byte("ID=ubuntu\nVERSION_ID=22.04\n"), 0o644))
	require.NoError(t, os.Mkdir(app.aptSourcesDir, 0o755))
	// Force immediate, offline fast-path rejection so tests exercise apt fallback.
	require.NoError(t, os.WriteFile(filepath.Join(app.aptSourcesDir, "microsoft-prod.list"), []byte("deb invalid\n"), 0o644))
	app.cmdRun = func(cmd *exec.Cmd) error {
		require.Equal(t, []string{app.vhdPath(), "version"}, cmd.Args, "unexpected acquisition")
		_, err := fmt.Fprintln(cmd.Stdout, source)
		return err
	}
	return app
}

func testRuleConfig(t *testing.T, rules ...hotfixRule) hotfixConfig {
	t.Helper()
	if rules == nil {
		rules = []hotfixRule{}
	}
	data, err := json.Marshal(rules)
	require.NoError(t, err)
	return hotfixConfig{
		HotfixRules: data,
		Version:     "202612.10.8",
		Hotfixes:    map[string]string{"202612.10": "202612.10.9"},
	}
}

func TestHotfixRuleSelection(t *testing.T) {
	tests := []struct {
		name   string
		source string
		change func(*hotfixRule)
		want   string
	}{
		{"newer cross version", "202612.10.0", func(*hotfixRule) {}, "202612.20.1"},
		{"exact match", "202612.10.1", func(r *hotfixRule) { r.SourceVersions = hotfixSourceVersions{Exact: "202612.10.1"} }, "202612.20.1"},
		{"equal target", "202612.10.1", func(r *hotfixRule) { r.TargetANCVersion = "202612.10.1" }, ""},
		{"older target", "202612.10.1", func(r *hotfixRule) { r.TargetANCVersion = "202612.10.0" }, ""},
		{"below source range", "202612.09.9", func(*hotfixRule) {}, ""},
		{"exclusive upper bound", "202612.20.0", func(*hotfixRule) {}, ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			rule := testHotfixRule()
			tt.change(&rule)
			target, err := selectHotfixRuleVersion([]hotfixRule{rule}, tt.source)
			require.NoError(t, err)
			assert.Equal(t, tt.want, target)
		})
	}
	_, err := selectHotfixRuleVersion([]hotfixRule{testHotfixRule()}, "dev")
	require.ErrorContains(t, err, "baked ANC version")
}

func TestHotfixRulesPresenceAndInvalidPrecedence(t *testing.T) {
	original := Version
	Version = "202612.10.0"
	t.Cleanup(func() { Version = original })
	for _, raw := range []string{"[]", "null", "{}", `""`, `[{}]`, `[null]`} {
		t.Run(raw, func(t *testing.T) {
			app := testRuleConsumerApp(t, "202612.10.0")
			payload := `{"version":"202612.10.8","hotfixes":{"202612.10":"202612.10.9"},"hotfix_rules":` + raw + `}`
			cfg, err := parseHotfixConfig([]byte(payload))
			require.NotNil(t, cfg.HotfixRules)
			if raw == "[]" {
				require.NoError(t, err)
			} else {
				require.Error(t, err)
			}
			target, selectionErr := app.resolveBinaryHotfixVersion(context.Background(), &cfg)
			assert.Empty(t, target, "must not use legacy targeting")
			if raw != "[]" {
				require.Error(t, selectionErr)
			}
			require.NoError(t, os.WriteFile(app.hotfixVersionPath, []byte(payload), 0o644))
			require.NoError(t, app.downloadHotfix(context.Background()))
			_, err = os.Stat(app.hotfixPath())
			require.True(t, os.IsNotExist(err), "empty/invalid rules must not stage a binary")
		})
	}
	app := testRuleConsumerApp(t, "unused")
	legacy, err := parseHotfixConfig([]byte(`{"version":"202612.10.8","hotfixes":{"202612.10":"202612.10.9"}}`))
	require.NoError(t, err)
	assert.Nil(t, legacy.HotfixRules)
	target, err := app.resolveBinaryHotfixVersion(context.Background(), &legacy)
	require.NoError(t, err)
	assert.Equal(t, "202612.10.9", target)
}

func TestHotfixRulesDownloadUsesBakedIdentityAndExistingAcquisition(t *testing.T) {
	original := Version
	Version = "202701.01.9" // The running/downloaded version must not define the source.
	t.Cleanup(func() { Version = original })
	app := testRuleConsumerApp(t, "202612.10.0")
	rule := testHotfixRule()
	cfg := testRuleConfig(t, rule)
	data, err := json.Marshal(cfg)
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(app.hotfixVersionPath, data, 0o644))
	require.NoError(t, os.WriteFile(app.pkgPath(), []byte("authenticated package binary"), 0o755))
	versionRunner := app.cmdRun
	var commands []string
	app.cmdRun = func(cmd *exec.Cmd) error {
		if cmd.Args[0] == app.vhdPath() {
			return versionRunner(cmd)
		}
		commands = append(commands, strings.Join(cmd.Args, " "))
		return nil
	}
	require.NoError(t, app.downloadHotfix(context.Background()))
	require.Len(t, commands, 3, "existing dpkg reconciliation, apt update and apt install")
	assert.Contains(t, commands[2], "aks-node-controller=202612.20.1*")
	staged, err := os.ReadFile(app.hotfixPath())
	require.NoError(t, err)
	assert.Equal(t, "authenticated package binary", string(staged))
	outcomes := repositoryEvents(t, app, "RepositoryDownloadOutcome")
	require.Len(t, outcomes, 1)
	assert.Equal(t, repositoryRoutePackageManager, outcomes[0].Route)
	assert.Equal(t, "success", outcomes[0].Outcome)
	assert.Equal(t, rule.TargetANCVersion, outcomes[0].Target)
}

func TestHotfixRulesDownloadNoTargetOrFailureDoesNotStageBinary(t *testing.T) {
	for _, scenario := range []string{"equal", "older", "no match", "overlap", "version failure", "acquisition failure"} {
		t.Run(scenario, func(t *testing.T) {
			app := testRuleConsumerApp(t, "202612.10.1")
			rule := testHotfixRule()
			switch scenario {
			case "equal":
				rule.TargetANCVersion = "202612.10.1"
			case "older":
				rule.TargetANCVersion = "202612.10.0"
			case "no match":
				rule.SourceVersions = hotfixSourceVersions{Exact: "202612.11.0"}
			}
			cfg := testRuleConfig(t, rule)
			if scenario == "overlap" {
				second := rule
				cfg = testRuleConfig(t, rule, second)
			}
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			runner := app.cmdRun
			app.cmdRun = func(cmd *exec.Cmd) error {
				if scenario == "version failure" {
					return errors.New("baked binary unavailable")
				}
				if cmd.Args[0] == app.vhdPath() {
					return runner(cmd)
				}
				require.Equal(t, "acquisition failure", scenario)
				cancel() // Bound package-manager retry sleeps.
				return context.Canceled
			}
			err := app.downloadBinaryHotfixIfNeeded(ctx, &cfg)
			if scenario == "acquisition failure" {
				require.Error(t, err)
			} else {
				require.NoError(t, err, "invalid selection fails open")
			}
			_, err = os.Stat(app.hotfixPath())
			require.True(t, os.IsNotExist(err))
		})
	}
}

func TestHotfixRulesPreserveLegacyScriptApplication(t *testing.T) {
	original := Version
	Version = "202612.10.0"
	t.Cleanup(func() { Version = original })
	for _, raw := range []string{"[]", "null"} {
		t.Run(raw, func(t *testing.T) {
			app := testRuleConsumerApp(t, "202612.10.0")
			app.nodeCustomDataPath = filepath.Join(t.TempDir(), "nodecustomdata.yml")
			marker := filepath.Join(t.TempDir(), "script-marker")
			payload := fmt.Sprintf("write_files:\n- path: %s\n  permissions: \"0644\"\n  content: preserved-script\n", marker)
			require.NoError(t, os.WriteFile(app.nodeCustomDataPath, []byte(payload), 0o600))
			cfg := testRuleConfig(t)
			cfg.HotfixRules = json.RawMessage(raw)
			cfg.ScriptsVersion = "202612.10.1"
			data, err := json.Marshal(cfg)
			require.NoError(t, err)
			require.NoError(t, os.WriteFile(app.hotfixVersionPath, data, 0o644))
			require.NoError(t, app.downloadHotfix(context.Background()))
			content, err := os.ReadFile(marker)
			require.NoError(t, err)
			assert.Equal(t, "preserved-script", string(content))
		})
	}
}
