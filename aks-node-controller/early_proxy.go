package main

import (
	"context"
	"crypto/x509"
	"encoding/base64"
	"encoding/pem"
	"fmt"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"strings"

	"github.com/Azure/agentbaker/aks-node-controller/pkg/nodeconfigutils"
	"github.com/urfave/cli/v3"
)

// earlyProxySettings follows the same input precedence as provisioning. Phase 2, which
// has no node config, continues to use the existing launcher path.
func earlyProxySettings(flags ProvisionFlags) (httpProxy, httpsProxy, noProxy, ca string, err error) {
	if flags.NBCCmd != "" {
		var data []byte
		data, err = os.ReadFile(flags.NBCCmd)
		if err != nil {
			return "", "", "", "", fmt.Errorf("read NBC command: %w", err)
		}
		vars := parseEnvVarsFromNBCCmdContent(string(data))
		for _, key := range []string{"HTTP_PROXY_URLS", "HTTPS_PROXY_URLS", "NO_PROXY_URLS", "HTTP_PROXY_TRUSTED_CA", "SHOULD_CONFIGURE_HTTP_PROXY"} {
			if _, ok := vars[key]; !ok {
				return "", "", "", "", fmt.Errorf("NBC command missing %s", key)
			}
		}
		if vars["SHOULD_CONFIGURE_HTTP_PROXY"] == "true" {
			return vars["HTTP_PROXY_URLS"], vars["HTTPS_PROXY_URLS"], vars["NO_PROXY_URLS"], vars["HTTP_PROXY_TRUSTED_CA"], nil
		}
		return "", "", "", "", nil
	}

	data, err := os.ReadFile(flags.ProvisionConfig)
	if err != nil {
		return "", "", "", "", fmt.Errorf("read provision config: %w", err)
	}
	cfg, err := nodeconfigutils.UnmarshalConfigurationV1(data)
	if err != nil {
		return "", "", "", "", fmt.Errorf("decode provision config: %w", err)
	}
	proxy := cfg.GetHttpProxyConfig()
	if proxy.GetHttpProxy() == "" && proxy.GetHttpsProxy() == "" {
		return "", "", "", "", nil
	}
	return proxy.GetHttpProxy(), proxy.GetHttpsProxy(), strings.Join(proxy.GetNoProxyEntries(), ","), proxy.GetProxyTrustedCa(), nil
}

var systemCABundles = []string{
	"/etc/ssl/certs/ca-certificates.crt",
	"/etc/pki/tls/certs/ca-bundle.crt",
	"/etc/ssl/cert.pem",
	"/etc/pki/tls/cacert.pem",
	"/etc/pki/ca-trust/extracted/pem/tls-ca-bundle.pem",
	"/etc/ssl/certs/ca-bundle.crt",
}

func earlyProxyBundle(dir, encodedCA string, candidates []string) (string, error) {
	ca, err := base64.StdEncoding.DecodeString(strings.Join(strings.Fields(encodedCA), ""))
	if err != nil {
		return "", fmt.Errorf("decode proxy CA: %w", err)
	}
	rest := ca
	count := 0
	for len(strings.TrimSpace(string(rest))) > 0 {
		var block *pem.Block
		block, rest = pem.Decode(rest)
		if block == nil || block.Type != "CERTIFICATE" {
			return "", fmt.Errorf("proxy CA is not a PEM certificate bundle")
		}
		if _, parseErr := x509.ParseCertificate(block.Bytes); parseErr != nil {
			return "", fmt.Errorf("parse proxy CA certificate: %w", parseErr)
		}
		count++
	}
	if count == 0 {
		return "", fmt.Errorf("proxy CA contains no certificates")
	}
	var system []byte
	for _, path := range candidates {
		system, err = os.ReadFile(path)
		if err == nil && len(system) > 0 {
			break
		}
		system = nil
	}
	if len(system) == 0 {
		return "", fmt.Errorf("no system CA bundle found")
	}
	path := filepath.Join(dir, "ca-bundle.pem")
	bundle := append(append(system, '\n'), ca...)
	// dir is created by MkdirTemp in the trusted runtime directory.
	if err := os.WriteFile(path, bundle, 0600); err != nil { // #nosec G703
		return "", fmt.Errorf("write early CA bundle: %w", err)
	}
	return path, nil
}

func (a *App) earlyProxyCommand() *cli.Command {
	return &cli.Command{
		Name:  "early-proxy",
		Usage: "Run early initialization and acquisition with node proxy settings",
		Flags: []cli.Flag{
			&cli.StringFlag{Name: "provision-config"},
			&cli.StringFlag{Name: "nbc-cmd"},
		},
		Action: func(ctx context.Context, cmd *cli.Command) error {
			args := cmd.Args().Slice()
			if len(args) != 2 || args[1] != "--early" {
				return fmt.Errorf("early-proxy requires a launcher and --early")
			}
			err := a.runEarlyProxy(ctx, ProvisionFlags{ProvisionConfig: cmd.String("provision-config"), NBCCmd: cmd.String("nbc-cmd")}, args)
			if err != nil {
				slog.Error("early proxy setup failed", "error", err)
			}
			return err
		},
	}
}

func (a *App) runEarlyProxy(ctx context.Context, flags ProvisionFlags, args []string) error {
	env, cleanup, err := prepareEarlyProxy(flags, "/run/aks", "/etc/apt/apt.conf.d", systemCABundles)
	if err != nil {
		return err
	}
	defer cleanup()
	// The launcher path comes from the VHD launcher, never from node configuration.
	child := exec.CommandContext(ctx, "/bin/bash", args...) // #nosec G204
	child.Env, child.Stdout, child.Stderr = env, os.Stdout, os.Stderr
	if err := a.cmdRun(child); err != nil {
		return fmt.Errorf("early proxy launcher: %w", err)
	}
	return nil
}

func prepareEarlyProxy(flags ProvisionFlags, runtimeDir, aptPartsDir string, candidates []string) ([]string, func(), error) {
	httpProxy, httpsProxy, noProxy, ca, err := earlyProxySettings(flags)
	if err != nil {
		return nil, nil, err
	}
	env := os.Environ()
	if strings.TrimSpace(noProxy) != "*" {
		noProxy = strings.Trim(noProxy+",168.63.129.16,169.254.169.254", ",")
	}
	for key, value := range map[string]string{
		"HTTP_PROXY": httpProxy, "http_proxy": httpProxy,
		"HTTPS_PROXY": httpsProxy, "https_proxy": httpsProxy,
		"NO_PROXY": noProxy, "no_proxy": noProxy,
		"ALL_PROXY": "", "all_proxy": "",
	} {
		env = append(env, key+"="+value)
	}
	if mkdirErr := os.MkdirAll(runtimeDir, 0755); mkdirErr != nil {
		return nil, nil, fmt.Errorf("create early proxy runtime directory: %w", mkdirErr)
	}
	dir, err := os.MkdirTemp(runtimeDir, "early-proxy-")
	if err != nil {
		return nil, nil, fmt.Errorf("create early proxy directory: %w", err)
	}
	cleanup := func() {
		if removeErr := os.RemoveAll(dir); removeErr != nil {
			slog.Warn("failed to remove early proxy files", "error", removeErr)
		}
	}
	parts := filepath.Join(dir, "apt-parts")
	if mkdirErr := os.Mkdir(parts, 0700); mkdirErr != nil {
		cleanup()
		return nil, nil, fmt.Errorf("create early apt configuration directory: %w", mkdirErr)
	}
	entries, err := os.ReadDir(aptPartsDir)
	if err != nil && !os.IsNotExist(err) {
		cleanup()
		return nil, nil, fmt.Errorf("read apt configuration directory: %w", err)
	}
	for _, entry := range entries {
		// basePrep may have captured the bake VM's proxy in this file. Keep all
		// other APT settings, but use the current node's environment instead.
		if entry.Name() == "95proxy" {
			continue
		}
		if err := os.Symlink(filepath.Join(aptPartsDir, entry.Name()), filepath.Join(parts, entry.Name())); err != nil {
			cleanup()
			return nil, nil, fmt.Errorf("link apt configuration: %w", err)
		}
	}
	aptSettings := fmt.Sprintf("Dir::Etc::parts \"%s\";\n", parts)
	if ca != "" {
		bundle, err := earlyProxyBundle(dir, ca, candidates)
		if err != nil {
			cleanup()
			return nil, nil, err
		}
		aptSettings += fmt.Sprintf("Acquire::https::CaInfo \"%s\";\n", bundle)
		env = append(env, "SSL_CERT_FILE="+bundle, "CURL_CA_BUNDLE="+bundle,
			"AKS_EARLY_PROXY_CA_BUNDLE="+bundle)
	}
	aptConfig := filepath.Join(dir, "apt.conf")
	if err := os.WriteFile(aptConfig, []byte(aptSettings), 0600); err != nil {
		cleanup()
		return nil, nil, fmt.Errorf("write early apt configuration: %w", err)
	}
	env = append(env, "APT_CONFIG="+aptConfig)
	return env, cleanup, nil
}
