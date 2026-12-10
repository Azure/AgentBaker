package main

import (
	"bufio"
	"fmt"
	"regexp"
	"strings"
)

// Component is a platform-authorized registration. Desired state can only choose
// a revision, configuration values and an image; it cannot supply units,
// commands, mounts or file paths.
type Component struct {
	Name             string
	HostUnit         string
	HostAuxUnits     []string
	ContainerUnit    string
	ConfigPath       string
	ContainerEnvPath string
	HealthPort       int
	HealthPath       string
	HealthContains   string
	ValidateConfig   func(string) error
}

var components = map[string]Component{
	"node-exporter": {
		Name:             "node-exporter",
		HostUnit:         "node-exporter.service",
		HostAuxUnits:     []string{"node-exporter-restart.path"},
		ContainerUnit:    "aks-node-service-node-exporter.service",
		ConfigPath:       "/etc/default/node-exporter",
		ContainerEnvPath: "/etc/aks-node-service/node-exporter/container.env",
		HealthPort:       19100,
		HealthPath:       "/metrics",
		HealthContains:   "node_",
		ValidateConfig:   validateNodeExporterConfig,
	},
}

var (
	revisionRe    = regexp.MustCompile(`^[A-Za-z0-9._-]{1,64}$`)
	imageDigestRe = regexp.MustCompile(`@sha256:[a-f0-9]{64}$`)
	collectorArg  = regexp.MustCompile(`^--(no-)?collector\.[A-Za-z0-9_.-]+(=[^\s"'$\x60\\]*)?$`)
)

func validateNodeExporterConfig(content string) error {
	validators := map[string]func(string) error{
		"NODE_EXPORTER_EXTRA_ARGS": func(v string) error {
			for _, arg := range strings.Fields(v) {
				if !collectorArg.MatchString(arg) {
					return fmt.Errorf("unsupported node-exporter argument %q: only --collector.* / --no-collector.* flags are allowed", arg)
				}
			}
			return nil
		},
		"NODE_EXPORTER_TLS_ENABLED": oneOf("true", "false"),
		"NODE_EXPORTER_TLS_CLIENT_AUTH": oneOf("NoClientCert", "RequestClientCert", "RequireAnyClientCert",
			"VerifyClientCertIfGiven", "RequireAndVerifyClientCert"),
	}
	seen := map[string]bool{}
	scanner := bufio.NewScanner(strings.NewReader(content))
	for n := 1; scanner.Scan(); n++ {
		line := strings.TrimSpace(scanner.Text())
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		key, value, ok := strings.Cut(line, "=")
		if !ok {
			return fmt.Errorf("line %d: expected KEY=VALUE", n)
		}
		validate, ok := validators[key]
		if !ok {
			return fmt.Errorf("line %d: key %q is not an allowed node-exporter setting", n, key)
		}
		if seen[key] {
			return fmt.Errorf("line %d: duplicate key %q", n, key)
		}
		seen[key] = true
		if err := validate(strings.Trim(value, `"`)); err != nil {
			return fmt.Errorf("line %d: %w", n, err)
		}
	}
	return scanner.Err()
}

func oneOf(allowed ...string) func(string) error {
	return func(v string) error {
		for _, a := range allowed {
			if v == a {
				return nil
			}
		}
		return fmt.Errorf("value %q must be one of %v", v, allowed)
	}
}

func validateImage(ref string, allowedRegistries []string) error {
	if !imageDigestRe.MatchString(ref) {
		return fmt.Errorf("image %q must be pinned by digest (@sha256:<64 hex>)", ref)
	}
	registry, _, ok := strings.Cut(ref, "/")
	if !ok {
		return fmt.Errorf("image %q must include a registry host", ref)
	}
	for _, r := range allowedRegistries {
		if registry == r {
			return nil
		}
	}
	return fmt.Errorf("registry %q is not in the allowed list %v", registry, allowedRegistries)
}
