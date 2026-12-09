package config

import (
	"context"
	"testing"

	"github.com/urfave/cli/v3"
)

func TestPrePublicationValidationFlag(t *testing.T) {
	original := Config
	t.Cleanup(func() { Config = original })

	for _, tt := range []struct {
		name string
		env  string
		args []string
		want bool
	}{
		{name: "default"},
		{name: "environment true", env: "True", want: true},
		{name: "environment false", env: "false"},
		{name: "flag", args: []string{"--pre-publication-validation"}, want: true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Setenv("E2E_PREPUBLICATION_VALIDATION", tt.env)
			Config = DefaultConfiguration()
			var flag cli.Flag
			for _, f := range Flags() {
				if f.Names()[0] == "pre-publication-validation" {
					flag = f
					break
				}
			}
			if flag == nil {
				t.Fatal("pre-publication flag missing")
			}
			cmd := &cli.Command{Flags: []cli.Flag{flag}}
			if err := cmd.Run(context.Background(), append([]string{"test"}, tt.args...)); err != nil {
				t.Fatal(err)
			}
			if Config.PrePublicationValidation != tt.want {
				t.Fatalf("pre-publication mode = %t, want %t", Config.PrePublicationValidation, tt.want)
			}
		})
	}
}
