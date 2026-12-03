//go:build !linux

package main

import (
	"fmt"
	"os/exec"
)

func configureTdnfMountNamespace(_ *exec.Cmd) {}

func mountTdnfProxyCA(_ string) error {
	return fmt.Errorf("temporary tdnf CA bundle requires Linux")
}

func execTdnf(_ string) error {
	return fmt.Errorf("tdnf requires Linux")
}
