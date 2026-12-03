package main

import (
	"context"
	"fmt"
	"os"

	"github.com/urfave/cli/v3"
)

func (a *App) earlyTdnfCommand() *cli.Command {
	return &cli.Command{
		Name:   "early-tdnf",
		Hidden: true,
		Action: func(_ context.Context, cmd *cli.Command) error {
			if cmd.NArg() != 1 {
				return fmt.Errorf("early-tdnf requires a package version")
			}
			bundle := os.Getenv("AKS_EARLY_PROXY_CA_BUNDLE")
			if bundle == "" {
				return fmt.Errorf("early-tdnf requires a temporary CA bundle")
			}
			if err := mountTdnfProxyCA(bundle); err != nil {
				return err
			}
			return execTdnf(cmd.Args().First())
		},
	}
}

func (a *App) retryTdnfWithProxyCA(ctx context.Context, version string) error {
	executable, err := os.Executable()
	if err != nil {
		return fmt.Errorf("locate ANC executable for tdnf: %w", err)
	}
	return a.retryCommandWithSetup(ctx, executable, configureTdnfMountNamespace, "early-tdnf", version)
}
