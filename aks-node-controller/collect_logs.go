package main

import (
	"archive/zip"
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"github.com/urfave/cli/v3"
)

const (
	linuxLogCollector   = "/opt/azure/containers/aks-log-collector.sh"
	windowsLogCollector = `C:\k\debug\collect-windows-logs.ps1`
	maxSASURLLength     = 16 * 1024
	logCollectionLimit  = 15 * time.Minute
)

func collectLogsCommand() *cli.Command {
	return &cli.Command{
		Name:        "collect-logs",
		Usage:       "Collect node logs and upload a ZIP to an Azure Blob SAS URL",
		ArgsUsage:   "<signed-blob-url | ->",
		Description: "Pass - to read the signed URL from standard input and keep it out of process arguments.",
		Action: func(ctx context.Context, cmd *cli.Command) error {
			if cmd.Args().Len() != 1 {
				err := errors.New("collect-logs requires exactly one signed Blob URL or - to read from standard input")
				slog.Error("collect-logs failed", "error", err)
				return err
			}
			destination, err := readLogDestination(cmd.Args().First(), cmd.Root().Reader)
			if err != nil {
				slog.Error("collect-logs failed", "error", err)
				return err
			}
			ctx, cancel := context.WithTimeout(ctx, logCollectionLimit)
			defer cancel()
			client := &http.Client{
				CheckRedirect: func(*http.Request, []*http.Request) error {
					return http.ErrUseLastResponse
				},
			}
			err = collectAndUploadLogs(ctx, destination, collectNodeLogArchive, client)
			if err != nil {
				slog.Error("collect-logs failed", "error", err)
			}
			return err
		},
	}
}

func readLogDestination(value string, stdin io.Reader) (*url.URL, error) {
	if value == "-" {
		data, err := io.ReadAll(io.LimitReader(stdin, maxSASURLLength+1))
		if err != nil || len(data) > maxSASURLLength {
			return nil, errors.New("cannot read the signed Blob URL from standard input")
		}
		value = strings.TrimSpace(string(data))
	}
	if len(value) > maxSASURLLength {
		return nil, errors.New("signed Blob URL is too long")
	}
	u, err := url.Parse(value)
	if err != nil || u.Scheme != "https" || u.User != nil ||
		u.Port() != "" || u.Fragment != "" || !isAzureBlobHost(u.Hostname()) {
		return nil, errors.New("expected an HTTPS Azure Blob SAS URL")
	}
	container, blob, ok := strings.Cut(strings.TrimPrefix(u.Path, "/"), "/")
	query, err := url.ParseQuery(u.RawQuery)
	if !ok || container == "" || blob == "" || err != nil || query.Get("sig") == "" {
		return nil, errors.New("expected an Azure Blob SAS URL for a specific blob")
	}
	return u, nil
}

func isAzureBlobHost(host string) bool {
	account, suffix, ok := strings.Cut(strings.ToLower(host), ".")
	if !ok || account == "" || strings.Trim(account, "abcdefghijklmnopqrstuvwxyz0123456789") != "" {
		return false
	}
	switch suffix {
	case "blob.core.windows.net", "blob.core.usgovcloudapi.net", "blob.core.chinacloudapi.cn",
		"privatelink.blob.core.windows.net", "privatelink.blob.core.usgovcloudapi.net", "privatelink.blob.core.chinacloudapi.cn":
		return true
	default:
		return false
	}
}

type nodeLogCollector func(context.Context, string) (string, error)

func collectAndUploadLogs(ctx context.Context, destination *url.URL, collect nodeLogCollector, client *http.Client) error {
	dir, err := os.MkdirTemp("", "anc-node-logs-")
	if err != nil {
		return fmt.Errorf("create log collection directory: %w", err)
	}
	defer func() {
		if err := os.RemoveAll(dir); err != nil {
			slog.Warn("failed to clean up the log collection directory", "error", err)
		}
	}()

	archive, err := collect(ctx, dir)
	if err != nil {
		return fmt.Errorf("collect node logs: %w", err)
	}
	file, err := os.Open(archive)
	if err != nil {
		return fmt.Errorf("open node log archive: %w", err)
	}
	defer file.Close()
	info, err := file.Stat()
	if err != nil {
		return fmt.Errorf("stat node log archive: %w", err)
	}
	if !info.Mode().IsRegular() {
		return errors.New("node log archive is not a regular file")
	}
	if err := validateNodeLogArchive(ctx, file, info.Size()); err != nil {
		return fmt.Errorf("validate node log archive: %w", err)
	}
	return uploadNodeLogArchive(ctx, client, destination, file, info.Size())
}

func collectNodeLogArchive(ctx context.Context, dir string) (string, error) {
	switch runtime.GOOS {
	case "linux":
		return collectLinuxNodeLogs(ctx, dir, linuxLogCollector)
	case "windows":
		return collectWindowsNodeLogs(ctx, dir, windowsLogCollector)
	default:
		return "", errors.New("node log collection is supported only on Linux and Windows")
	}
}

// Move the bundle to ANC's private directory before the collector's EXIT trap runs.
const linuxLogHandoff = `
umask 077
__SOURCED__=1 . "$1" || exit 1
declare -F collectLogs >/dev/null || exit 1
LOG_BUNDLE_DIR="$2"
LOG_BUNDLE="$2/collector-output.zip"
destination="$2/node-logs.zip"
uploadLogBundle() { mv -- "$1" "$destination"; }
collectLogs
`

func collectLinuxNodeLogs(ctx context.Context, dir, collector string) (string, error) {
	cmd := exec.CommandContext(ctx, "bash", "-c", linuxLogHandoff, "anc-collect-logs", collector, dir) //nolint:gosec // fixed script and separate path arguments
	if err := cmd.Run(); err != nil {
		return "", fmt.Errorf("run Linux log collector (requires synchronous upload hook): %w", err)
	}
	path := filepath.Join(dir, "node-logs.zip")
	if _, err := os.Stat(path); errors.Is(err, os.ErrNotExist) {
		return "", errors.New("Linux log collector did not produce a bundle (collection may be disabled)")
	}
	return path, nil
}

func collectWindowsNodeLogs(ctx context.Context, dir, collector string) (string, error) {
	cmd := exec.CommandContext(ctx, "powershell.exe", "-NoProfile", "-NonInteractive", "-File", collector) //nolint:gosec // fixed collector script path
	cmd.Dir = dir
	cmd.Env = append(cmd.Environ(), "TEMP="+dir, "TMP="+dir)
	if err := cmd.Run(); err != nil {
		return "", fmt.Errorf("run Windows log collector: %w", err)
	}
	matches, err := filepath.Glob(filepath.Join(dir, "*_logs.zip"))
	if err != nil || len(matches) != 1 {
		return "", errors.New("Windows log collector did not produce exactly one log bundle")
	}
	return matches[0], nil
}

type logArchiveReader struct {
	done <-chan struct{}
	io.Reader
}

func (r logArchiveReader) Read(p []byte) (int, error) {
	select {
	case <-r.done:
		return 0, context.Canceled
	default:
		return r.Reader.Read(p)
	}
}

func validateNodeLogArchive(ctx context.Context, file io.ReaderAt, size int64) error {
	archive, err := zip.NewReader(file, size)
	if err != nil {
		return err
	}
	hasLogs := false
	for _, entry := range archive.File {
		if !entry.Mode().IsRegular() {
			continue
		}
		reader, err := entry.Open()
		if err != nil {
			return err
		}
		n, err := io.Copy(io.Discard, logArchiveReader{done: ctx.Done(), Reader: reader})
		_ = reader.Close()
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if err != nil {
			return err
		}
		if n > 0 && path.Base(entry.Name) != "collect-windows-logs-output.log" {
			hasLogs = true
		}
	}
	if !hasLogs {
		return errors.New("log archive contains no diagnostic data")
	}
	return nil
}

func uploadNodeLogArchive(ctx context.Context, client *http.Client, destination *url.URL, file *os.File, size int64) error {
	// Keep the archive open until the caller's cleanup by giving HTTP a reader rather than the file's Close method.
	req, err := http.NewRequestWithContext(ctx, http.MethodPut, destination.String(), io.NewSectionReader(file, 0, size))
	if err != nil {
		return errors.New("cannot create node log upload request")
	}
	req.ContentLength = size
	req.Header.Set("Content-Type", "application/zip")
	req.Header.Set("x-ms-blob-type", "BlockBlob")
	req.Header.Set("x-ms-version", "2021-12-02")
	resp, err := client.Do(req)
	if err != nil {
		// HTTP errors may include the query string, which carries the SAS credential.
		if ctx.Err() != nil {
			return fmt.Errorf("upload node log archive: %w", ctx.Err())
		}
		return errors.New("node log upload request failed")
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusCreated {
		return fmt.Errorf("node log upload failed: HTTP %d", resp.StatusCode)
	}
	return nil
}
