package youtube

import (
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/seiortech/mtools-sdk/pluginapi"
)

var (
	ErrInvalidURL          = errors.New("invalid URL: must be a valid http(s):// link")
	ErrMissingBinary       = errors.New("yt-dlp binary not found: configure path or download binary")
	ErrMissingFFmpeg       = errors.New("ffmpeg binary not found: required for merging, clipping, audio conversion, or embedding")
	ErrInvalidTimeRange    = errors.New("invalid time range: use HH:MM:SS, MM:SS, or seconds, with start < end")
	ErrInvalidProxyURL     = errors.New("invalid proxy URL: must use http, https, or socks5 scheme")
	ErrInvalidCookiesFile  = errors.New("cookies file not found or is a directory")
	ErrInvalidRateLimit    = errors.New("invalid rate limit: use a number with optional K, M, or G suffix (e.g. 5M)")
	ErrPlaylistFetchFailed = errors.New("failed to fetch playlist metadata")
)

var (
	lookPath   = exec.LookPath
	httpClient = &http.Client{
		Transport: &http.Transport{
			Proxy: http.ProxyFromEnvironment,
			DialContext: (&net.Dialer{
				Timeout:   15 * time.Second,
				KeepAlive: 30 * time.Second,
			}).DialContext,
			TLSHandshakeTimeout:   15 * time.Second,
			ResponseHeaderTimeout: 30 * time.Second,
			IdleConnTimeout:       60 * time.Second,
		},
	}
)

// ParseURL validates that raw is a valid HTTP(S) URL with a non-empty host.
func ParseURL(raw string) (string, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" || strings.HasPrefix(raw, "-") {
		return "", ErrInvalidURL
	}

	u, err := url.Parse(raw)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return "", ErrInvalidURL
	}

	return raw, nil
}

// ParseProgressLine extracts progress metrics from a yt-dlp stdout line without regexp overhead.
func ParseProgressLine(line string) (pluginapi.Progress, bool) {
	line = strings.TrimSpace(line)
	if line == "" {
		return pluginapi.Progress{}, false
	}

	// Custom template format: "<pct>%|<speed>|<eta>"
	if pctIdx := strings.IndexByte(line, '%'); pctIdx > 0 {
		rest := line[pctIdx+1:]
		if p1 := strings.IndexByte(rest, '|'); p1 >= 0 {
			afterP1 := rest[p1+1:]
			if p2 := strings.IndexByte(afterP1, '|'); p2 >= 0 {
				if pct, err := strconv.ParseFloat(strings.TrimSpace(line[:pctIdx]), 64); err == nil {
					speed := strings.TrimSpace(afterP1[:p2])
					eta := strings.TrimSpace(afterP1[p2+1:])
					if sp := strings.IndexAny(eta, " \t"); sp >= 0 {
						eta = eta[:sp]
					}
					msg := speed
					if eta != "" {
						if msg != "" {
							msg += " · ETA " + eta
						} else {
							msg = "ETA " + eta
						}
					}
					return pluginapi.Progress{
						Done:    pct,
						Total:   100,
						Unit:    "%",
						Message: msg,
					}, true
				}
			}
		}
	}

	// Fallback yt-dlp format: "[download]  75.0% of ..."
	if after, ok := strings.CutPrefix(line, "[download]"); ok {
		after = strings.TrimSpace(after)
		if pctIdx := strings.IndexByte(after, '%'); pctIdx > 0 {
			if pct, err := strconv.ParseFloat(strings.TrimSpace(after[:pctIdx]), 64); err == nil {
				return pluginapi.Progress{
					Done:    pct,
					Total:   100,
					Unit:    "%",
					Message: line,
				}, true
			}
		}
	}

	return pluginapi.Progress{}, false
}

// VideoMetadata stores video attributes returned by yt-dlp.
type VideoMetadata struct {
	ID             string         `json:"id"`
	Title          string         `json:"title"`
	Channel        string         `json:"channel"`
	Uploader       string         `json:"uploader"`
	Duration       float64        `json:"duration"`
	DurationString string         `json:"duration_string"`
	ViewCount      int64          `json:"view_count"`
	ThumbnailURL   string         `json:"thumbnail"`
	Formats        []StreamFormat `json:"formats"`
}

// StreamFormat describes an individual audio or video stream from yt-dlp.
type StreamFormat struct {
	FormatID       string  `json:"format_id"`
	Ext            string  `json:"ext"`
	Resolution     string  `json:"resolution"`
	Height         int     `json:"height"`
	FPS            float64 `json:"fps"`
	VCodec         string  `json:"vcodec"`
	ACodec         string  `json:"acodec"`
	ABR            float64 `json:"abr"`
	Filesize       int64   `json:"filesize"`
	FilesizeApprox int64   `json:"filesize_approx"`
	FormatNote     string  `json:"format_note"`
}

// FormatOption represents a dropdown item with display label and raw format identifier.
type FormatOption struct {
	Label string
	Value string
}

// CommandOptions specifies all parameters to build a yt-dlp execution command.
type CommandOptions struct {
	BinaryPath          string
	FFmpegPath          string
	URL                 string
	OutputDir           string
	VideoStream         string // "bestvideo", "137", "none", etc.
	AudioStream         string // "bestaudio", "140", "none", etc.
	OutputFormat        string // "mp4", "mkv", "webm", "mp3", "m4a", "opus", "flac", "wav"
	AudioQuality        string // "", "0".."9" or "320K", "192K", "128K"
	EmbedSubs           bool
	SubLangs            string
	WriteAutoSubs       bool
	EmbedThumbnail      bool
	EmbedChapters       bool
	EmbedMetadata       bool
	SponsorBlockMode    string   // "", "remove", "mark"
	SponsorBlockCats    []string // sponsor, intro, outro, selfpromo, interaction
	TimeRangeStart      string
	TimeRangeEnd        string
	ForceKeyframesCuts  bool
	CookiesFromBrowser  string // "", "chrome", "firefox", "safari", "edge", "brave"
	CookiesFile         string
	ProxyURL            string
	RateLimit           string
	ConcurrentFragments int
	CustomFilename      string
	IsPlaylistItem      bool
	RedactSecrets       bool
}

// ParseTimestampSeconds parses "HH:MM:SS", "MM:SS", or seconds into total seconds.
func ParseTimestampSeconds(raw string) (float64, error) {
	s := strings.TrimSpace(raw)
	if s == "" {
		return 0, ErrInvalidTimeRange
	}
	parts := strings.Split(s, ":")
	if len(parts) > 3 {
		return 0, ErrInvalidTimeRange
	}
	var total float64
	for _, p := range parts {
		if p == "" {
			return 0, ErrInvalidTimeRange
		}
		v, err := strconv.ParseFloat(p, 64)
		if err != nil || v < 0 {
			return 0, ErrInvalidTimeRange
		}
		total = total*60 + v
	}
	return total, nil
}

// ParseTimeRange validates start/end timestamps and formats a yt-dlp --download-sections spec.
func ParseTimeRange(start, end string) (string, error) {
	s := strings.TrimSpace(start)
	e := strings.TrimSpace(end)
	if s == "" && e == "" {
		return "", nil
	}
	var startSec, endSec float64
	var err error
	if s != "" {
		startSec, err = ParseTimestampSeconds(s)
		if err != nil {
			return "", ErrInvalidTimeRange
		}
	}
	if e != "" {
		endSec, err = ParseTimestampSeconds(e)
		if err != nil {
			return "", ErrInvalidTimeRange
		}
	}
	if s != "" && e != "" && startSec >= endSec {
		return "", ErrInvalidTimeRange
	}
	if s == "" {
		s = "0"
	}
	if e == "" {
		e = "inf"
	}
	return fmt.Sprintf("*%s-%s", s, e), nil
}

// ParseRateLimit validates a yt-dlp --limit-rate value (e.g. "5M", "500K").
func ParseRateLimit(raw string) (string, error) {
	s := strings.TrimSpace(raw)
	if s == "" {
		return "", nil
	}
	check := s
	switch check[len(check)-1] {
	case 'K', 'M', 'G', 'k', 'm', 'g':
		check = check[:len(check)-1]
	}
	if check == "" {
		return "", ErrInvalidRateLimit
	}
	v, err := strconv.ParseFloat(check, 64)
	if err != nil || v <= 0 {
		return "", ErrInvalidRateLimit
	}
	return s, nil
}

// ParseProxyURL validates a proxy URL (http, https, socks5, socks5h).
func ParseProxyURL(raw string) (string, error) {
	s := strings.TrimSpace(raw)
	if s == "" {
		return "", nil
	}
	u, err := url.Parse(s)
	if err != nil || u.Host == "" {
		return "", ErrInvalidProxyURL
	}
	switch strings.ToLower(u.Scheme) {
	case "http", "https", "socks5", "socks5h":
		return s, nil
	default:
		return "", ErrInvalidProxyURL
	}
}

// ValidateCookiesFile checks that a cookies file exists and is not a directory.
func ValidateCookiesFile(path string) (string, error) {
	s := strings.TrimSpace(path)
	if s == "" {
		return "", nil
	}
	fi, err := os.Stat(s)
	if err != nil || fi.IsDir() {
		return "", ErrInvalidCookiesFile
	}
	return s, nil
}

// IsPlaylistURL reports whether rawURL looks like a YouTube playlist or channel URL.
func IsPlaylistURL(rawURL string) bool {
	u, err := url.Parse(strings.TrimSpace(rawURL))
	if err != nil {
		return false
	}
	if u.Query().Get("list") != "" {
		return true
	}
	p := strings.ToLower(u.Path)
	return strings.HasPrefix(p, "/playlist") ||
		strings.HasPrefix(p, "/channel/") ||
		strings.HasPrefix(p, "/@") ||
		strings.HasPrefix(p, "/c/")
}

// NeedsFFmpeg reports whether the selected options require ffmpeg for post-processing or merging.
func NeedsFFmpeg(opts CommandOptions) bool {
	if strings.TrimSpace(opts.TimeRangeStart) != "" || strings.TrimSpace(opts.TimeRangeEnd) != "" {
		return true
	}
	if opts.EmbedSubs || opts.EmbedThumbnail || opts.EmbedChapters || opts.EmbedMetadata {
		return true
	}
	if opts.SponsorBlockMode == "remove" {
		return true
	}
	switch opts.OutputFormat {
	case "mp3", "m4a", "opus", "flac", "wav":
		return true
	}
	video := opts.VideoStream
	if video == "" {
		video = "bestvideo"
	}
	audio := opts.AudioStream
	if audio == "" {
		audio = "bestaudio"
	}
	return video != "none" && audio != "none"
}

func isAudioOnlyFormat(ext string) bool {
	switch ext {
	case "mp3", "m4a", "opus", "flac", "wav":
		return true
	default:
		return false
	}
}

func redactProxyURL(raw string) string {
	u, err := url.Parse(raw)
	if err != nil || u.User == nil {
		return raw
	}
	u.User = url.User("[REDACTED]")
	return u.String()
}

// BuildArgs constructs the argv slice for yt-dlp execution.
func BuildArgs(opts CommandOptions) []string {
	args := []string{
		"--newline",
		"--progress-template", "%(progress._percent_str)s|%(progress._speed_str)s|%(progress._eta_str)s",
		"--no-playlist",
		"--continue",
		"--retries", "10",
		"--fragment-retries", "10",
		"--retry-sleep", "exp=1:30",
		"--file-access-retries", "3",
		"--socket-timeout", "30",
	}

	if opts.FFmpegPath != "" {
		args = append(args, "--ffmpeg-location", filepath.Dir(opts.FFmpegPath))
	}

	if opts.OutputDir != "" {
		args = append(args, "-P", opts.OutputDir)
	}

	if strings.TrimSpace(opts.CustomFilename) != "" {
		name := filepath.Base(strings.TrimSpace(opts.CustomFilename))
		name = strings.ReplaceAll(name, "/", "")
		name = strings.ReplaceAll(name, "\\", "")
		if name != "" && name != "." {
			if ext := filepath.Ext(name); ext != "" && !strings.Contains(name, "%(") {
				name = strings.TrimSuffix(name, ext) + ".%(ext)s"
			} else if !strings.Contains(name, "%(ext)s") {
				name = name + ".%(ext)s"
			}
			args = append(args, "-o", name)
		}
	}

	video := opts.VideoStream
	if video == "" {
		video = "bestvideo"
	}
	audio := opts.AudioStream
	if audio == "" {
		audio = "bestaudio"
	}

	switch {
	case isAudioOnlyFormat(opts.OutputFormat):
		// Always extract audio without downloading video when an audio-only container is selected.
		args = append(args, "-x", "--audio-format", opts.OutputFormat)
		if opts.AudioQuality != "" {
			args = append(args, "--audio-quality", opts.AudioQuality)
		}
		if audio != "none" && audio != "bestaudio" {
			args = append(args, "-f", audio)
		}
	case video == "none" && audio != "none":
		if audio == "bestaudio" {
			args = append(args, "-x")
		} else {
			args = append(args, "-f", audio)
		}
		if opts.AudioQuality != "" {
			args = append(args, "--audio-quality", opts.AudioQuality)
		}
	case video != "none" && audio == "none":
		args = append(args, "-f", video)
		if opts.OutputFormat != "" {
			args = append(args, "--remux-video", opts.OutputFormat)
		}
	default:
		formatSpec := video + "+" + audio
		if video == "bestvideo" && audio == "bestaudio" {
			formatSpec = "bestvideo+bestaudio/best"
		}
		args = append(args, "-f", formatSpec)
		if opts.OutputFormat != "" {
			args = append(args, "--merge-output-format", opts.OutputFormat)
		}
	}

	if opts.EmbedSubs {
		args = append(args, "--embed-subs")
		if strings.TrimSpace(opts.SubLangs) != "" {
			args = append(args, "--sub-langs", strings.TrimSpace(opts.SubLangs))
		}
		if opts.WriteAutoSubs {
			args = append(args, "--write-auto-subs")
		}
	}

	if opts.EmbedThumbnail {
		args = append(args, "--embed-thumbnail")
	}
	if opts.EmbedChapters {
		args = append(args, "--embed-chapters")
	}
	if opts.EmbedMetadata {
		args = append(args, "--embed-metadata")
	}

	if opts.SponsorBlockMode != "" && len(opts.SponsorBlockCats) > 0 {
		cats := strings.Join(opts.SponsorBlockCats, ",")
		switch opts.SponsorBlockMode {
		case "remove":
			args = append(args, "--sponsorblock-remove", cats)
		case "mark":
			args = append(args, "--sponsorblock-mark", cats)
		}
	}

	if section, err := ParseTimeRange(opts.TimeRangeStart, opts.TimeRangeEnd); err == nil && section != "" {
		args = append(args, "--download-sections", section)
		if opts.ForceKeyframesCuts {
			args = append(args, "--force-keyframes-at-cuts")
		}
	}

	if opts.CookiesFromBrowser != "" && opts.CookiesFromBrowser != "none" {
		args = append(args, "--cookies-from-browser", opts.CookiesFromBrowser)
	} else if strings.TrimSpace(opts.CookiesFile) != "" {
		val := strings.TrimSpace(opts.CookiesFile)
		if opts.RedactSecrets {
			val = "[REDACTED]"
		}
		args = append(args, "--cookies", val)
	}

	if strings.TrimSpace(opts.ProxyURL) != "" {
		val := strings.TrimSpace(opts.ProxyURL)
		if opts.RedactSecrets {
			val = redactProxyURL(val)
		}
		args = append(args, "--proxy", val)
	}

	if strings.TrimSpace(opts.RateLimit) != "" {
		args = append(args, "--limit-rate", strings.TrimSpace(opts.RateLimit))
	}

	if opts.ConcurrentFragments > 1 {
		args = append(args, "-N", strconv.Itoa(opts.ConcurrentFragments))
	}

	if opts.URL != "" {
		u := opts.URL
		if opts.RedactSecrets {
			u = pluginapi.RedactURL(u)
		}
		args = append(args, "--", u)
	}

	return args
}

// BuildCommandString formats the exact yt-dlp command line for user display and copy (with secrets redacted).
func BuildCommandString(opts CommandOptions) string {
	opts.RedactSecrets = true
	bin := opts.BinaryPath
	if bin == "" {
		bin = "yt-dlp"
	}
	args := BuildArgs(opts)
	parts := make([]string, 0, len(args)+1)
	parts = append(parts, quoteArg(bin))
	skipNext := false
	for _, arg := range args {
		if skipNext {
			skipNext = false
			continue
		}
		switch arg {
		case "--newline", "--continue":
			continue
		case "--progress-template", "--retries", "--fragment-retries", "--retry-sleep", "--file-access-retries", "--socket-timeout":
			skipNext = true
			continue
		case "--":
			continue
		}
		parts = append(parts, quoteArg(arg))
	}
	return strings.Join(parts, " ")
}

func quoteArg(s string) string {
	if strings.ContainsAny(s, " \t\n\"'$&;|<>*?[]()") {
		return strconv.Quote(s)
	}
	return s
}
