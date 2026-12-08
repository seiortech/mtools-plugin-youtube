package youtube

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os/exec"
	"sort"
	"strings"
	"time"

	"github.com/seiortech/mtools-sdk/pluginapi"
)

const maxStderrCapture = 64 * 1024

// MetadataOptions carries optional auth/proxy settings for metadata preview commands.
type MetadataOptions struct {
	CookiesFromBrowser string
	CookiesFile        string
	ProxyURL           string
}

func appendMetadataOptions(args []string, opts MetadataOptions) []string {
	if opts.CookiesFromBrowser != "" && opts.CookiesFromBrowser != "none" {
		args = append(args, "--cookies-from-browser", opts.CookiesFromBrowser)
	} else if strings.TrimSpace(opts.CookiesFile) != "" {
		args = append(args, "--cookies", strings.TrimSpace(opts.CookiesFile))
	}
	if strings.TrimSpace(opts.ProxyURL) != "" {
		args = append(args, "--proxy", strings.TrimSpace(opts.ProxyURL))
	}
	return args
}

func runMetadataCommand(ctx context.Context, binPath string, args []string, onLog func(string)) ([]byte, error) {
	cmd := exec.CommandContext(ctx, binPath, args...)
	prepareCommand(cmd)
	cmd.WaitDelay = 2 * time.Second

	var stdoutBuf bytes.Buffer
	cmd.Stdout = &stdoutBuf

	stderrPipe, err := cmd.StderrPipe()
	if err != nil {
		return nil, fmt.Errorf("failed to open stderr pipe: %w", err)
	}

	if err := cmd.Start(); err != nil {
		return nil, err
	}

	var stderrBuf bytes.Buffer
	stderrDone := make(chan struct{})
	go func() {
		defer close(stderrDone)
		scanner := bufio.NewScanner(stderrPipe)
		scanner.Buffer(make([]byte, 0, 64*1024), 1024*1024)
		for scanner.Scan() {
			line := strings.TrimSpace(scanner.Text())
			if line == "" {
				continue
			}
			if stderrBuf.Len() < maxStderrCapture {
				if stderrBuf.Len() > 0 {
					stderrBuf.WriteByte('\n')
				}
				stderrBuf.WriteString(line)
			}
			if onLog != nil {
				onLog(line)
			}
		}
		if sErr := scanner.Err(); sErr != nil && onLog != nil {
			onLog(fmt.Sprintf("[stderr-scan-error] %v", sErr))
		}
	}()

	<-stderrDone
	if err := cmd.Wait(); err != nil {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		errMsg := ExtractLastError(stderrBuf.String())
		if errMsg == "" {
			errMsg = err.Error()
		}
		pluginapi.LoggerFromContext(ctx).With("component", "metadata").Debug("metadata command failed", "error", pluginapi.RedactString(errMsg))
		return nil, errors.New(errMsg)
	}

	return stdoutBuf.Bytes(), nil
}

// FetchMetadata queries yt-dlp for video metadata and stream formats.
func FetchMetadata(ctx context.Context, binPath string, videoURL string) (*VideoMetadata, error) {
	return FetchMetadataWithOptions(ctx, binPath, videoURL, MetadataOptions{}, nil)
}

// FetchMetadataWithLogs queries yt-dlp for video metadata while streaming stderr CLI logs.
func FetchMetadataWithLogs(ctx context.Context, binPath string, videoURL string, onLog func(string)) (*VideoMetadata, error) {
	return FetchMetadataWithOptions(ctx, binPath, videoURL, MetadataOptions{}, onLog)
}

// FetchMetadataWithOptions queries yt-dlp for video metadata with optional auth/proxy settings.
func FetchMetadataWithOptions(ctx context.Context, binPath string, videoURL string, opts MetadataOptions, onLog func(string)) (*VideoMetadata, error) {
	sanitizedURL, err := ParseURL(videoURL)
	if err != nil {
		return nil, err
	}
	if binPath == "" {
		return nil, ErrMissingBinary
	}

	args := appendMetadataOptions([]string{"--dump-single-json", "--no-playlist"}, opts)
	args = append(args, "--", sanitizedURL)
	raw, err := runMetadataCommand(ctx, binPath, args, onLog)
	if err != nil {
		if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
			return nil, err
		}
		return nil, fmt.Errorf("metadata fetch failed: %w", err)
	}

	var meta VideoMetadata
	if err := json.Unmarshal(raw, &meta); err != nil {
		return nil, fmt.Errorf("failed to parse video metadata: %w", err)
	}

	if meta.Channel == "" && meta.Uploader != "" {
		meta.Channel = meta.Uploader
	}
	if meta.DurationString == "" && meta.Duration > 0 {
		m := int(meta.Duration) / 60
		s := int(meta.Duration) % 60
		meta.DurationString = fmt.Sprintf("%d:%02d", m, s)
	}

	return &meta, nil
}

func shortVideoCodec(vcodec string) string {
	l := strings.ToLower(vcodec)
	switch {
	case strings.HasPrefix(l, "avc1"), strings.Contains(l, "h264"):
		return "H.264"
	case strings.HasPrefix(l, "vp09"), strings.HasPrefix(l, "vp9"):
		return "VP9"
	case strings.HasPrefix(l, "av01"), strings.Contains(l, "av1"):
		return "AV1"
	case strings.HasPrefix(l, "hev1"), strings.HasPrefix(l, "hvc1"), strings.Contains(l, "h265"):
		return "HEVC"
	default:
		return ""
	}
}

func shortAudioCodec(acodec string) string {
	l := strings.ToLower(acodec)
	switch {
	case strings.Contains(l, "opus"):
		return "Opus"
	case strings.HasPrefix(l, "mp4a"), strings.Contains(l, "aac"):
		return "AAC"
	case strings.Contains(l, "vorbis"):
		return "Vorbis"
	case strings.Contains(l, "flac"):
		return "FLAC"
	default:
		return ""
	}
}

// ExtractVideoOptions extracts sorted video stream options from metadata formats.
func ExtractVideoOptions(formats []StreamFormat) []FormatOption {
	options := []FormatOption{
		{Label: "Auto (Best Video)", Value: "bestvideo"},
	}

	type item struct {
		f StreamFormat
	}
	var videos []item
	for _, f := range formats {
		if f.VCodec != "" && f.VCodec != "none" && f.Height > 0 {
			videos = append(videos, item{f: f})
		}
	}

	sort.Slice(videos, func(i, j int) bool {
		if videos[i].f.Height != videos[j].f.Height {
			return videos[i].f.Height > videos[j].f.Height
		}
		return videos[i].f.FPS > videos[j].f.FPS
	})

	seen := make(map[string]bool)
	for _, v := range videos {
		f := v.f
		fpsStr := ""
		if f.FPS > 30 {
			fpsStr = fmt.Sprintf("%.0f", f.FPS)
		}
		sizeStr := ""
		size := f.Filesize
		if size == 0 {
			size = f.FilesizeApprox
		}
		if size > 0 {
			sizeStr = fmt.Sprintf(" · %.1f MB", float64(size)/1024/1024)
		}
		codec := shortVideoCodec(f.VCodec)
		codecStr := ""
		if codec != "" {
			codecStr = " · " + codec
		}
		label := fmt.Sprintf("%dp%s (%s%s)%s", f.Height, fpsStr, f.Ext, codecStr, sizeStr)
		if !seen[label] {
			seen[label] = true
			options = append(options, FormatOption{Label: label, Value: f.FormatID})
		}
	}

	options = append(options, FormatOption{Label: "Audio Only (No Video)", Value: "none"})
	return options
}

// ExtractAudioOptions extracts sorted audio stream options from metadata formats.
func ExtractAudioOptions(formats []StreamFormat) []FormatOption {
	options := []FormatOption{
		{Label: "Auto (Best Audio)", Value: "bestaudio"},
	}

	type item struct {
		f StreamFormat
	}
	var audios []item
	for _, f := range formats {
		if (f.VCodec == "" || f.VCodec == "none") && f.ACodec != "" && f.ACodec != "none" {
			audios = append(audios, item{f: f})
		}
	}

	sort.Slice(audios, func(i, j int) bool {
		return audios[i].f.ABR > audios[j].f.ABR
	})

	seen := make(map[string]bool)
	for _, a := range audios {
		f := a.f
		abrStr := ""
		if f.ABR > 0 {
			abrStr = fmt.Sprintf("%.0fkbps ", f.ABR)
		}
		sizeStr := ""
		size := f.Filesize
		if size == 0 {
			size = f.FilesizeApprox
		}
		if size > 0 {
			sizeStr = fmt.Sprintf(" · %.1f MB", float64(size)/1024/1024)
		}
		codec := shortAudioCodec(f.ACodec)
		codecStr := ""
		if codec != "" {
			codecStr = " · " + codec
		}
		label := fmt.Sprintf("%s(%s%s)%s", abrStr, f.Ext, codecStr, sizeStr)
		if !seen[label] {
			seen[label] = true
			options = append(options, FormatOption{Label: label, Value: f.FormatID})
		}
	}

	options = append(options, FormatOption{Label: "None (Muted)", Value: "none"})
	return options
}

// PlaylistEntry describes one item returned by yt-dlp --flat-playlist.
type PlaylistEntry struct {
	ID             string  `json:"id"`
	Title          string  `json:"title"`
	Uploader       string  `json:"uploader"`
	Channel        string  `json:"channel"`
	Duration       float64 `json:"duration"`
	DurationString string  `json:"duration_string"`
	URL            string  `json:"url"`
	WebpageURL     string  `json:"webpage_url"`
	Index          int     `json:"playlist_index"`
}

// PlaylistMetadata describes a playlist or channel returned by yt-dlp --flat-playlist.
type PlaylistMetadata struct {
	ID       string          `json:"id"`
	Title    string          `json:"title"`
	Channel  string          `json:"channel"`
	Uploader string          `json:"uploader"`
	Entries  []PlaylistEntry `json:"entries"`
}

// ParsePlaylistMetadataJSON parses yt-dlp --flat-playlist --dump-single-json output.
func ParsePlaylistMetadataJSON(raw []byte) (*PlaylistMetadata, error) {
	var pm PlaylistMetadata
	if err := json.Unmarshal(raw, &pm); err != nil {
		return nil, fmt.Errorf("%w: %v", ErrPlaylistFetchFailed, err)
	}
	if pm.Channel == "" && pm.Uploader != "" {
		pm.Channel = pm.Uploader
	}
	for i := range pm.Entries {
		e := &pm.Entries[i]
		if e.Index == 0 {
			e.Index = i + 1
		}
		if e.Channel == "" && e.Uploader != "" {
			e.Channel = e.Uploader
		}
		if e.URL == "" && e.WebpageURL != "" {
			e.URL = e.WebpageURL
		} else if e.URL == "" && e.ID != "" {
			e.URL = "https://www.youtube.com/watch?v=" + e.ID
		} else if e.URL != "" && !strings.HasPrefix(e.URL, "http") && e.ID != "" {
			e.URL = "https://www.youtube.com/watch?v=" + e.ID
		}
		if e.DurationString == "" && e.Duration > 0 {
			m := int(e.Duration) / 60
			s := int(e.Duration) % 60
			e.DurationString = fmt.Sprintf("%d:%02d", m, s)
		}
	}
	if len(pm.Entries) == 0 {
		return nil, fmt.Errorf("%w: no entries found", ErrPlaylistFetchFailed)
	}
	return &pm, nil
}

// FetchPlaylistMetadata queries yt-dlp for flat playlist entries.
func FetchPlaylistMetadata(ctx context.Context, binPath, playlistURL string) (*PlaylistMetadata, error) {
	return FetchPlaylistMetadataWithOptions(ctx, binPath, playlistURL, MetadataOptions{}, nil)
}

// FetchPlaylistMetadataWithLogs queries yt-dlp for flat playlist entries while streaming stderr CLI logs.
func FetchPlaylistMetadataWithLogs(ctx context.Context, binPath, playlistURL string, onLog func(string)) (*PlaylistMetadata, error) {
	return FetchPlaylistMetadataWithOptions(ctx, binPath, playlistURL, MetadataOptions{}, onLog)
}

// FetchPlaylistMetadataWithOptions queries yt-dlp for flat playlist entries with optional auth/proxy settings.
func FetchPlaylistMetadataWithOptions(ctx context.Context, binPath, playlistURL string, opts MetadataOptions, onLog func(string)) (*PlaylistMetadata, error) {
	sanitizedURL, err := ParseURL(playlistURL)
	if err != nil {
		return nil, err
	}
	if binPath == "" {
		return nil, ErrMissingBinary
	}

	args := appendMetadataOptions([]string{"--flat-playlist", "--dump-single-json"}, opts)
	args = append(args, "--", sanitizedURL)
	raw, err := runMetadataCommand(ctx, binPath, args, onLog)
	if err != nil {
		if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
			return nil, err
		}
		return nil, fmt.Errorf("%w: %v", ErrPlaylistFetchFailed, err)
	}

	return ParsePlaylistMetadataJSON(raw)
}
