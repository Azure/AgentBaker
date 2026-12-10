package main

import (
	"os/exec"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

func TestCloudUbuntuRepositoryInitializationIndependentOfOptIn(t *testing.T) {
	c := newTestCloudInitializer(t, cloudTestUbuntu)
	serveCloudTestResponses(t, c, nil, `{"IsOptedInForRootCerts":false}`)
	var commands []string
	run := c.run
	c.run = func(cmd *exec.Cmd) error {
		commands = append(commands, strings.Join(cmd.Args, " "))
		return run(cmd)
	}
	require.NoError(t, c.initialize(t.Context(), cloudInitConfig{
		Location: "westus2", RepoDepotEndpoint: c.wireEndpoint + "/ubuntu/", Timeout: time.Minute,
	}))
	require.Equal(t, []string{"gpg --dearmor", "gpg --dearmor", "apt-get update"}, commands)
	require.FileExists(t, c.path(defaultAptSourcesDir+"/ubuntu.sources"))
}

func TestCloudRPMRepositoryInitializationIndependentOfOptIn(t *testing.T) {
	c := newTestCloudInitializer(t, "ID=azurelinux\n")
	serveCloudTestResponses(t, c, nil, `{"IsOptedInForRootCerts":false}`)
	var commands []string
	c.run = func(cmd *exec.Cmd) error {
		commands = append(commands, strings.Join(cmd.Args, " "))
		return nil
	}
	require.NoError(t, c.initialize(t.Context(), cloudInitConfig{
		Location: "westus2", RepoDepotEndpoint: "https://repo.example/ubuntu", Timeout: time.Minute,
	}))
	require.Equal(t, []string{"dnf makecache -y"}, commands)
	require.FileExists(t, c.path(defaultYumReposDir+"/azurelinux-base.repo"))
}

func TestCloudRepositorySetupFailureStillStopsInitialization(t *testing.T) {
	c := newTestCloudInitializer(t, cloudTestUbuntu)
	serveCloudTestResponses(t, c, nil, `{"IsOptedInForRootCerts":false}`)
	c.run = func(*exec.Cmd) error {
		t.Fatal("an invalid endpoint must not reach package cache refresh")
		return nil
	}
	err := c.initialize(t.Context(), cloudInitConfig{
		Location: "westus2", RepoDepotEndpoint: "not-a-url", Timeout: time.Minute,
	})
	require.ErrorContains(t, err, "invalid RepoDepot endpoint")
}
