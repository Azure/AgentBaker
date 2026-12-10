package main

import (
	"context"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"

	"github.com/Azure/agentbaker/aks-node-controller/helpers"
)

func main() {
	// defer calls are not executed on os.Exit
	logCleanup := configureLogging()
	app := App{
		cmdRun:      cmdRunner,
		eventLogger: helpers.NewEventLogger(osCfg.EventsDirPath),
	}

	exitCode := app.Run(context.Background(), os.Args)
	logCleanup()

	os.Exit(exitCode)
}

func configureLogging() func() {
	sub := ""
	if len(os.Args) > 1 {
		sub = os.Args[1]
	}
	setStderrLogger := func() func() {
		slog.SetDefault(slog.New(slog.NewJSONHandler(os.Stderr, nil)))
		return func() {}
	}
	// generalize prepares an image for capture, so it must not leave a log file in the image.
	if sub == generalizeCommand {
		return setStderrLogger()
	}
	logPath := setupLogPath()

	if err := os.MkdirAll(filepath.Dir(logPath), 0755); err != nil {
		fmt.Printf("failed to create log directory: %s\n", err)
		os.Exit(1)
	}

	logFile, err := os.OpenFile(logPath, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0644) //nolint:gosec // log is read for node diagnostics
	if err != nil {
		if sub == egressCheckCommand {
			return setStderrLogger()
		}
		fmt.Printf("failed to open log file: %s\n", err)
		os.Exit(1)
	}
	mw := io.MultiWriter(logFile, os.Stderr)
	logger := slog.New(slog.NewJSONHandler(mw, nil))
	slog.SetDefault(logger)
	return func() {
		err := logFile.Close()
		if err != nil {
			// stdout is important, don't pollute with non-important warnings
			_, _ = fmt.Fprintf(os.Stderr, "failed to close log file: %s\n", err)
		}
	}
}

func setupLogPath() string {
	// Try to create production directory first
	if err := os.MkdirAll(filepath.Dir(osCfg.LogPath), 0755); err == nil {
		return osCfg.LogPath
	}
	// If directory creation fails, fallback to current directory
	return "aks-node-controller.log"
}
