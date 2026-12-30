package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"

	"github.com/Azure/agentbaker/aks-node-controller/internal/imageverifier"
	"github.com/urfave/cli/v3"
)

// errImageBlocked makes verify-image exit non-zero, which tells containerd to block the pull.
var errImageBlocked = errors.New("image blocked by signature verification")

// verifyImageCommand implements containerd's bindir image-verifier contract. CSE installs a
// wrapper in /opt/containerd/image-verifier/bin that execs this command with containerd's
// arguments: -name <image> -digest <digest> -stdin-media-type <type>.
func (a *App) verifyImageCommand() *cli.Command {
	return &cli.Command{
		Name:  "verify-image",
		Usage: "containerd image verifier: require a Microsoft signature on first-party MCR images",
		Flags: []cli.Flag{
			&cli.StringFlag{Name: "name", Usage: "image name being pulled", Required: true},
			&cli.StringFlag{Name: "digest", Usage: "digest of the image's root manifest or index", Required: true},
			// containerd writes the root descriptor to stdin; the digest flag already identifies it.
			&cli.StringFlag{Name: "stdin-media-type", Usage: "media type of the descriptor on stdin (ignored)"},
		},
		Action: func(ctx context.Context, cmd *cli.Command) error {
			return a.runVerifyImage(ctx, cmd.String("name"), cmd.String("digest"))
		},
	}
}

func (a *App) runVerifyImage(ctx context.Context, name, digest string) error {
	ctx, cancel := context.WithTimeout(ctx, imageverifier.DefaultTimeout)
	defer cancel()

	verify := a.verifyImage
	if verify == nil {
		verify = verifyImageWithDefaultVerifier
	}
	stdout := a.stdout
	if stdout == nil {
		stdout = os.Stdout
	}

	decision, err := verify(ctx, name, digest)
	if err != nil {
		// Fail closed: a verifier that cannot start must not silently allow first-party images.
		decision = imageverifier.Decision{Reason: fmt.Sprintf("blocked: image verifier unavailable: %v", err)}
	}
	slog.Info("image signature verification", "image", name, "digest", digest,
		"allow", decision.Allow, "enforced", decision.Enforced, "reason", decision.Reason)

	if _, werr := io.WriteString(stdout, decision.Reason+"\n"); werr != nil {
		slog.Warn("failed to write image verifier reason", "error", werr)
	}
	if !decision.Allow {
		return errImageBlocked
	}
	return nil
}

func verifyImageWithDefaultVerifier(ctx context.Context, name, digest string) (imageverifier.Decision, error) {
	v, err := imageverifier.New()
	if err != nil {
		return imageverifier.Decision{}, err
	}
	return v.Verify(ctx, name, digest), nil
}
