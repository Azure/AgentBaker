package main

import (
	"context"
	"log/slog"
	"strings"

	"github.com/Azure/agentbaker/aks-node-controller/internal/egresscheck"
	"github.com/urfave/cli/v3"
)

func (a *App) egressCheckCommand() *cli.Command {
	return &cli.Command{
		Name:  egressCheckCommand,
		Usage: "Probe cloud egress endpoints and record WALinuxAgent telemetry (fail-open)",
		Flags: []cli.Flag{
			&cli.StringFlag{Name: "config-file", Usage: "path to JSON egress-check config handoff file"},
			&cli.BoolFlag{Name: "delete-config", Usage: "unlink --config-file immediately after reading"},
			&cli.StringFlag{
				Name:  "events-dir",
				Value: osCfg.EventsDirPath,
				Usage: "override WALinuxAgent events output directory",
			},
		},
		Action: func(ctx context.Context, cmd *cli.Command) error {
			if extra := cmd.Args().Slice(); len(extra) > 0 {
				// Fail-open: egress-check always exits 0, matching check-hotfix.
				slog.Warn("ignoring unexpected egress-check arguments", "args", strings.Join(extra, " "))
			}
			if osCfg.EgressCheckConfigDir == "" {
				slog.Info("egress-check skipped on unsupported platform")
				return nil
			}
			egresscheck.Run(ctx, egresscheck.Options{
				ConfigFile:   cmd.String("config-file"),
				DeleteConfig: cmd.Bool("delete-config"),
				EventsDir:    cmd.String("events-dir"),
			})
			return nil
		},
	}
}

func (a *App) triggerEgressCheckFailOpen(ctx context.Context, cseEnv map[string]string, alreadyComplete bool) {
	defer func() {
		if r := recover(); r != nil {
			slog.Error("panic recovered while launching egress-check (fail-open)", "panic", r)
		}
	}()
	if osCfg.EgressCheckConfigDir == "" || len(cseEnv) == 0 {
		return
	}
	launch := a.launchEgressCheck
	if launch == nil {
		launch = egresscheck.LaunchDetached
	}
	if err := launch(ctx, configFromCSEEnv(cseEnv, alreadyComplete), egresscheck.LaunchOptions{
		ConfigDir: osCfg.EgressCheckConfigDir,
		EventsDir: osCfg.EventsDirPath,
	}); err != nil {
		slog.Warn("failed to launch detached egress-check (fail-open)", "error", err)
	}
}

func configFromCSEEnv(vars map[string]string, alreadyComplete bool) egresscheck.Config {
	return egresscheck.Config{
		MCRRepositoryBase:                       vars["MCR_REPOSITORY_BASE"],
		OutboundCommand:                         vars["OUTBOUND_COMMAND"],
		BootstrapProfileContainerRegistryServer: vars["BOOTSTRAP_PROFILE_CONTAINER_REGISTRY_SERVER"],
		PreProvisionOnly:                        strings.EqualFold(vars["PRE_PROVISION_ONLY"], "true"),
		TargetEnvironment:                       vars["TARGET_ENVIRONMENT"],
		IsCustomCloud:                           strings.EqualFold(vars["IS_CUSTOM_CLOUD"], "true"),
		Location:                                vars["LOCATION"],
		HTTPProxy:                               vars["HTTP_PROXY_URLS"],
		HTTPSProxy:                              vars["HTTPS_PROXY_URLS"],
		NoProxy:                                 vars["NO_PROXY_URLS"],
		AlreadyComplete:                         alreadyComplete,
	}
}
