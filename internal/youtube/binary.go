package youtube

import (
	"archive/zip"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"github.com/seiortech/mtools-sdk/bindiscover"
	"github.com/seiortech/mtools-sdk/pluginapi"
)

// BinaryName returns platform-appropriate yt-dlp executable name.
func BinaryName() string {
	if runtime.GOOS == "windows" {
		return "yt-dlp.exe"
	}
	return "yt-dlp"
}

// FFmpegBinaryName returns platform-appropriate ffmpeg executable name.
func FFmpegBinaryName() string {
	if runtime.GOOS == "windows" {
		return "ffmpeg.exe"
	}
	return "ffmpeg"
}

func resolveExecutable(binName, lookName, customPath, pluginDataDir string, notFoundErr error) (string, error) {
	if customPath != "" {
		if fi, err := os.Stat(customPath); err == nil && !fi.IsDir() {
			return customPath, nil
		}
	}

	if pluginDataDir != "" {
		managedRoot := filepath.Join(pluginDataDir, binName)
		if fi, err := os.Stat(managedRoot); err == nil && !fi.IsDir() {
			return managedRoot, nil
		}
		managedBin := filepath.Join(pluginDataDir, "bin", binName)
		if fi, err := os.Stat(managedBin); err == nil && !fi.IsDir() {
			return managedBin, nil
		}
	}

	if path, err := lookPath(lookName); err == nil {
		return path, nil
	}

	return "", notFoundErr
}

// ResolveFFmpeg locates ffmpeg executable in priority order:
// 1. Explicit path
// 2. Plugin data directory (root or bin/ subdir)
// 3. System PATH
func ResolveFFmpeg(customPath, pluginDataDir string) (string, error) {
	return resolveExecutable(FFmpegBinaryName(), "ffmpeg", customPath, pluginDataDir, ErrMissingFFmpeg)
}

// ResolveBinary locates yt-dlp executable in priority order:
// 1. Explicit path
// 2. Plugin data directory (root or bin/ subdir)
// 3. System PATH
func ResolveBinary(customPath, pluginDataDir string) (string, error) {
	return resolveExecutable(BinaryName(), "yt-dlp", customPath, pluginDataDir, ErrMissingBinary)
}

// DiscoverYTDLP discovers yt-dlp installations across configured path, shared tools, plugin data, and OS package managers.
func DiscoverYTDLP(ctx context.Context, configuredPath, sharedToolsDir, dataDir string, probeVersion bool) []bindiscover.Candidate {
	return DiscoverYTDLPWith(ctx, nil, configuredPath, sharedToolsDir, dataDir, probeVersion)
}

// DiscoverYTDLPWith runs yt-dlp discovery using the supplied Discoverer.
func DiscoverYTDLPWith(ctx context.Context, d bindiscover.Discoverer, configuredPath, sharedToolsDir, dataDir string, probeVersion bool) []bindiscover.Candidate {
	if d == nil {
		d = bindiscover.Default()
	}
	return d.Discover(ctx, bindiscover.Spec{
		Names:          []string{"yt-dlp"},
		ConfiguredPath: strings.TrimSpace(configuredPath),
		SharedToolsDir: strings.TrimSpace(sharedToolsDir),
		PluginDataDir:  strings.TrimSpace(dataDir),
		VersionArgs:    []string{"--version"},
		ProbeVersion:   probeVersion,
	})
}

// DiscoverFFmpeg discovers ffmpeg installations across configured path, shared tools, plugin data, and OS package managers.
func DiscoverFFmpeg(ctx context.Context, configuredPath, sharedToolsDir, dataDir string, probeVersion bool) []bindiscover.Candidate {
	return DiscoverFFmpegWith(ctx, nil, configuredPath, sharedToolsDir, dataDir, probeVersion)
}

// DiscoverFFmpegWith runs ffmpeg discovery using the supplied Discoverer.
func DiscoverFFmpegWith(ctx context.Context, d bindiscover.Discoverer, configuredPath, sharedToolsDir, dataDir string, probeVersion bool) []bindiscover.Candidate {
	if d == nil {
		d = bindiscover.Default()
	}
	return d.Discover(ctx, bindiscover.Spec{
		Names:          []string{"ffmpeg"},
		ConfiguredPath: strings.TrimSpace(configuredPath),
		SharedToolsDir: strings.TrimSpace(sharedToolsDir),
		PluginDataDir:  strings.TrimSpace(dataDir),
		VersionArgs:    []string{"-version"},
		ProbeVersion:   probeVersion,
	})
}

// ReleaseAssetURL returns official standalone GitHub release download URL for current OS and arch.
func ReleaseAssetURL() (string, error) {
	switch runtime.GOOS {
	case "darwin":
		return "https://github.com/yt-dlp/yt-dlp/releases/latest/download/yt-dlp_macos", nil
	case "linux":
		if runtime.GOARCH == "arm64" {
			return "https://github.com/yt-dlp/yt-dlp/releases/latest/download/yt-dlp_linux_aarch64", nil
		}
		return "https://github.com/yt-dlp/yt-dlp/releases/latest/download/yt-dlp_linux", nil
	case "windows":
		return "https://github.com/yt-dlp/yt-dlp/releases/latest/download/yt-dlp.exe", nil
	default:
		return "", fmt.Errorf("unsupported OS %q for auto-download", runtime.GOOS)
	}
}

// DownloadBinaryTo downloads the official yt-dlp standalone executable into targetPath.
func DownloadBinaryTo(ctx context.Context, targetPath string, progress func(pluginapi.Progress)) (string, error) {
	log := pluginapi.LoggerFromContext(ctx).With("component", "binary")
	assetURL, err := ReleaseAssetURL()
	if err != nil {
		log.Warn("yt-dlp release url lookup failed", "error", pluginapi.RedactString(err.Error()))
		return "", err
	}

	binDir := filepath.Dir(targetPath)
	if err := os.MkdirAll(binDir, 0755); err != nil {
		return "", fmt.Errorf("failed to create destination directory: %w", err)
	}

	log.Info("downloading yt-dlp binary", "target", filepath.Base(targetPath))
	tempPath := targetPath + ".tmp"
	if err := downloadURLToTempFile(ctx, assetURL, tempPath, 0755, progress); err != nil {
		if !errors.Is(err, context.Canceled) {
			log.Warn("yt-dlp binary download failed", "error", pluginapi.RedactString(err.Error()))
		}
		return "", err
	}

	if err := os.Chmod(tempPath, 0755); err != nil {
		_ = os.Remove(tempPath)
		return "", fmt.Errorf("failed to make binary executable: %w", err)
	}

	if err := os.Rename(tempPath, targetPath); err != nil {
		_ = os.Remove(tempPath)
		return "", fmt.Errorf("failed to replace binary: %w", err)
	}

	log.Info("yt-dlp binary download completed", "target", filepath.Base(targetPath))
	return targetPath, nil
}

const maxFFmpegArchiveBytes = 256 << 20 // 256 MiB safety cap

// FFmpegReleaseAssetURL returns the standalone ffmpeg .zip release URL for the host OS/arch.
func FFmpegReleaseAssetURL() (string, error) {
	switch runtime.GOOS {
	case "darwin":
		return "https://github.com/ffbinaries/ffbinaries-prebuilt/releases/download/v6.1/ffmpeg-6.1-macos-64.zip", nil
	case "linux":
		switch runtime.GOARCH {
		case "arm64":
			return "https://github.com/ffbinaries/ffbinaries-prebuilt/releases/download/v6.1/ffmpeg-6.1-linux-arm-64.zip", nil
		case "amd64":
			return "https://github.com/ffbinaries/ffbinaries-prebuilt/releases/download/v6.1/ffmpeg-6.1-linux-64.zip", nil
		default:
			return "", fmt.Errorf("unsupported Linux architecture %q for ffmpeg auto-download", runtime.GOARCH)
		}
	case "windows":
		return "https://github.com/ffbinaries/ffbinaries-prebuilt/releases/download/v6.1/ffmpeg-6.1-win-64.zip", nil
	default:
		return "", fmt.Errorf("unsupported OS %q for ffmpeg auto-download", runtime.GOOS)
	}
}

// DownloadFFmpegTo downloads the standalone ffmpeg binary for the current OS/arch into targetPath.
func DownloadFFmpegTo(ctx context.Context, targetPath string, progress func(pluginapi.Progress)) (string, error) {
	log := pluginapi.LoggerFromContext(ctx).With("component", "binary")
	assetURL, err := FFmpegReleaseAssetURL()
	if err != nil {
		log.Warn("ffmpeg release url lookup failed", "error", pluginapi.RedactString(err.Error()))
		return "", err
	}
	log.Info("downloading ffmpeg binary", "target", filepath.Base(targetPath))
	out, err := DownloadFFmpegFromURLTo(ctx, assetURL, targetPath, progress)
	if err != nil {
		if !errors.Is(err, context.Canceled) {
			log.Warn("ffmpeg binary download failed", "error", pluginapi.RedactString(err.Error()))
		}
		return "", err
	}
	log.Info("ffmpeg binary download completed", "target", filepath.Base(targetPath))
	return out, nil
}

// DownloadFFmpegFromURLTo downloads a .zip archive from assetURL and atomically installs the ffmpeg binary to targetPath.
func DownloadFFmpegFromURLTo(ctx context.Context, assetURL, targetPath string, progress func(pluginapi.Progress)) (string, error) {
	return downloadFFmpegFromURLWithClient(ctx, httpClient, assetURL, targetPath, progress)
}

func downloadFFmpegFromURLWithClient(ctx context.Context, client *http.Client, assetURL, targetPath string, progress func(pluginapi.Progress)) (string, error) {
	binDir := filepath.Dir(targetPath)
	if err := os.MkdirAll(binDir, 0755); err != nil {
		return "", fmt.Errorf("failed to create destination directory: %w", err)
	}

	tempZip := targetPath + ".zip.tmp"
	defer func() { _ = os.Remove(tempZip) }()

	if err := downloadURLToTempFileWithClient(ctx, client, assetURL, tempZip, 0600, func(pr pluginapi.Progress) {
		if progress != nil {
			// Scale download phase to 0..85% so extraction has room up to 100%.
			pr.Done = pr.Done * 0.85
			progress(pr)
		}
	}); err != nil {
		return "", err
	}

	if progress != nil {
		progress(pluginapi.Progress{
			Done:    90,
			Total:   100,
			Unit:    "%",
			Message: "Extracting ffmpeg binary...",
		})
	}

	if err := extractFFmpegFromZip(ctx, tempZip, targetPath); err != nil {
		return "", err
	}

	return targetPath, nil
}

func extractFFmpegFromZip(ctx context.Context, zipPath, targetPath string) error {
	zr, err := zip.OpenReader(zipPath)
	if err != nil {
		return fmt.Errorf("failed to open ffmpeg archive: %w", err)
	}
	defer zr.Close()

	wantName := FFmpegBinaryName()
	var matched *zip.File
	for _, f := range zr.File {
		if f.FileInfo().IsDir() {
			continue
		}
		if strings.Contains(f.Name, "..") {
			return fmt.Errorf("invalid archive entry path %q", f.Name)
		}
		if filepath.Base(f.Name) == wantName {
			matched = f
			break
		}
	}
	if matched == nil {
		return fmt.Errorf("ffmpeg archive missing %q executable", wantName)
	}
	if matched.UncompressedSize64 > maxFFmpegArchiveBytes {
		return fmt.Errorf("ffmpeg binary exceeds %d MiB limit", maxFFmpegArchiveBytes>>20)
	}

	rc, err := matched.Open()
	if err != nil {
		return fmt.Errorf("failed to read ffmpeg from archive: %w", err)
	}
	defer rc.Close()

	tempBin := targetPath + ".tmp"
	out, err := os.OpenFile(tempBin, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, 0755)
	if err != nil {
		return fmt.Errorf("failed to create temp binary: %w", err)
	}

	limited := io.LimitReader(rc, maxFFmpegArchiveBytes+1)
	buf := make([]byte, 32*1024)
	var written int64
	for {
		select {
		case <-ctx.Done():
			out.Close()
			_ = os.Remove(tempBin)
			return ctx.Err()
		default:
		}
		n, rErr := limited.Read(buf)
		if n > 0 {
			written += int64(n)
			if written > maxFFmpegArchiveBytes {
				out.Close()
				_ = os.Remove(tempBin)
				return fmt.Errorf("ffmpeg binary exceeds %d MiB limit", maxFFmpegArchiveBytes>>20)
			}
			if _, wErr := out.Write(buf[:n]); wErr != nil {
				out.Close()
				_ = os.Remove(tempBin)
				return fmt.Errorf("failed to write extracted binary: %w", wErr)
			}
		}
		if rErr != nil {
			if errors.Is(rErr, io.EOF) {
				break
			}
			out.Close()
			_ = os.Remove(tempBin)
			return fmt.Errorf("failed to extract ffmpeg binary: %w", rErr)
		}
	}

	if err := out.Sync(); err != nil {
		out.Close()
		_ = os.Remove(tempBin)
		return fmt.Errorf("failed to sync extracted binary: %w", err)
	}
	if err := out.Close(); err != nil {
		_ = os.Remove(tempBin)
		return fmt.Errorf("failed to close extracted binary: %w", err)
	}
	if err := os.Chmod(tempBin, 0755); err != nil {
		_ = os.Remove(tempBin)
		return fmt.Errorf("failed to make extracted binary executable: %w", err)
	}
	if err := os.Rename(tempBin, targetPath); err != nil {
		_ = os.Remove(tempBin)
		return fmt.Errorf("failed to install ffmpeg binary: %w", err)
	}
	return nil
}

func downloadURLToTempFile(ctx context.Context, assetURL, tempPath string, mode os.FileMode, progress func(pluginapi.Progress)) error {
	return downloadURLToTempFileWithClient(ctx, httpClient, assetURL, tempPath, mode, progress)
}

func downloadURLToTempFileWithClient(ctx context.Context, client *http.Client, assetURL, tempPath string, mode os.FileMode, progress func(pluginapi.Progress)) error {
	const maxAttempts = 3
	var lastErr error

	for attempt := 0; attempt < maxAttempts; attempt++ {
		if ctx.Err() != nil {
			_ = os.Remove(tempPath)
			return ctx.Err()
		}

		var offset int64
		if fi, err := os.Stat(tempPath); err == nil && fi.Size() > 0 {
			offset = fi.Size()
		}

		err := downloadURLAttempt(ctx, client, assetURL, tempPath, mode, offset, progress)
		if err == nil {
			return nil
		}
		if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
			_ = os.Remove(tempPath)
			return err
		}
		lastErr = err

		if attempt+1 < maxAttempts {
			delay := time.Duration(1<<attempt) * time.Second
			if progress != nil {
				progress(pluginapi.Progress{
					Done:    0,
					Total:   100,
					Unit:    "%",
					Message: fmt.Sprintf("Download interrupted — resuming in %s (attempt %d/%d)...", delay, attempt+2, maxAttempts),
				})
			}
			timer := time.NewTimer(delay)
			select {
			case <-ctx.Done():
				timer.Stop()
				_ = os.Remove(tempPath)
				return ctx.Err()
			case <-timer.C:
			}
		}
	}

	_ = os.Remove(tempPath)
	return lastErr
}

func downloadURLAttempt(ctx context.Context, client *http.Client, assetURL, tempPath string, mode os.FileMode, offset int64, progress func(pluginapi.Progress)) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, assetURL, nil)
	if err != nil {
		return fmt.Errorf("failed to create download request: %w", err)
	}
	if offset > 0 {
		req.Header.Set("Range", fmt.Sprintf("bytes=%d-", offset))
	}

	resp, err := client.Do(req)
	if err != nil {
		return fmt.Errorf("download request failed: %w", err)
	}
	defer resp.Body.Close()

	flags := os.O_WRONLY | os.O_CREATE
	var total int64
	var downloaded int64

	switch resp.StatusCode {
	case http.StatusPartialContent:
		flags |= os.O_APPEND
		downloaded = offset
		if resp.ContentLength > 0 {
			total = offset + resp.ContentLength
		}
	case http.StatusOK:
		flags |= os.O_TRUNC
		downloaded = 0
		total = resp.ContentLength
	case http.StatusRequestedRangeNotSatisfiable:
		// File already complete or range invalid; restart cleanly from 0.
		_ = os.Remove(tempPath)
		return fmt.Errorf("download server returned HTTP %d", resp.StatusCode)
	default:
		return fmt.Errorf("download server returned HTTP %d", resp.StatusCode)
	}

	f, err := os.OpenFile(tempPath, flags, mode)
	if err != nil {
		return fmt.Errorf("failed to create temp file: %w", err)
	}

	buf := make([]byte, 128*1024)
	var lastEmit time.Time

	for {
		select {
		case <-ctx.Done():
			f.Close()
			return ctx.Err()
		default:
		}

		n, rErr := resp.Body.Read(buf)
		if n > 0 {
			if _, wErr := f.Write(buf[:n]); wErr != nil {
				f.Close()
				return fmt.Errorf("failed to write download: %w", wErr)
			}
			downloaded += int64(n)
			if progress != nil && total > 0 && (time.Since(lastEmit) >= 100*time.Millisecond || downloaded >= total) {
				lastEmit = time.Now()
				progress(pluginapi.Progress{
					Done:    float64(downloaded) / float64(total) * 100,
					Total:   100,
					Unit:    "%",
					Message: fmt.Sprintf("%.1f / %.1f MB", float64(downloaded)/1024/1024, float64(total)/1024/1024),
				})
			}
		}

		if rErr != nil {
			if errors.Is(rErr, io.EOF) {
				break
			}
			f.Close()
			return fmt.Errorf("error reading response stream: %w", rErr)
		}
	}

	if err := f.Sync(); err != nil {
		f.Close()
		return fmt.Errorf("failed to sync download: %w", err)
	}

	if err := f.Close(); err != nil {
		return fmt.Errorf("failed to close download: %w", err)
	}

	return nil
}

// UpdateBinary runs yt-dlp -U to update the yt-dlp executable in place.
func UpdateBinary(ctx context.Context, binPath string) (string, error) {
	if binPath == "" {
		return "", ErrMissingBinary
	}
	log := pluginapi.LoggerFromContext(ctx).With("component", "binary")
	log.Info("updating yt-dlp binary")
	cmd := exec.CommandContext(ctx, binPath, "-U")
	prepareCommand(cmd)
	var outBuf, errBuf bytes.Buffer
	cmd.Stdout = &outBuf
	cmd.Stderr = &errBuf
	if err := cmd.Run(); err != nil {
		if ctx.Err() != nil {
			return "", ctx.Err()
		}
		msg := ExtractLastError(errBuf.String())
		if msg == "" {
			msg = err.Error()
		}
		log.Warn("yt-dlp binary update failed", "error", pluginapi.RedactString(msg))
		return "", fmt.Errorf("yt-dlp update failed: %s", msg)
	}
	log.Info("yt-dlp binary update completed")
	return stringsTrim(outBuf.String()), nil
}
