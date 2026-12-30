package main

import (
	"bytes"
	"context"
	"errors"
	"testing"

	"github.com/Azure/agentbaker/aks-node-controller/internal/imageverifier"
	"github.com/stretchr/testify/assert"
)

func TestVerifyImageCommand(t *testing.T) {
	const (
		image  = "mcr.microsoft.com/oss/v2/kubernetes/coredns:v1.9.4"
		digest = "sha256:1ce3c4dbc19d349b8446be75d6b035ec78cb43ca67c7d089a0783832a50c3957"
	)
	// The exact argv containerd's bindir verifier uses.
	args := []string{"aks-node-controller", "verify-image",
		"-name", image, "-digest", digest, "-stdin-media-type", "application/vnd.oci.descriptor.v1+json"}

	tests := []struct {
		name       string
		decision   imageverifier.Decision
		err        error
		wantExit   int
		wantStdout string
	}{
		{
			name:       "allowed image exits 0",
			decision:   imageverifier.Decision{Allow: true, Enforced: true, Reason: "has a valid Microsoft signature"},
			wantExit:   0,
			wantStdout: "has a valid Microsoft signature\n",
		},
		{
			name:       "blocked image exits non-zero with the reason on stdout",
			decision:   imageverifier.Decision{Enforced: true, Reason: "blocked: no valid Microsoft signature"},
			wantExit:   1,
			wantStdout: "blocked: no valid Microsoft signature\n",
		},
		{
			name:       "verifier that cannot start fails closed",
			err:        errors.New("parse embedded signing root"),
			wantExit:   1,
			wantStdout: "blocked: image verifier unavailable: parse embedded signing root\n",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var stdout bytes.Buffer
			var gotName, gotDigest string
			app := &App{
				stdout: &stdout,
				verifyImage: func(_ context.Context, n, d string) (imageverifier.Decision, error) {
					gotName, gotDigest = n, d
					return tt.decision, tt.err
				},
			}

			exit := app.Run(context.Background(), args)

			assert.Equal(t, tt.wantExit, exit)
			assert.Equal(t, tt.wantStdout, stdout.String())
			assert.Equal(t, image, gotName)
			assert.Equal(t, digest, gotDigest)
		})
	}
}
