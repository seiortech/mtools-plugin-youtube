package youtube

import (
	"context"
	"strings"
	"testing"

	"github.com/seiortech/mtools-sdk/bindiscover"
)

type fakeYTDiscoverer struct {
	gotSpec bindiscover.Spec
	cands   []bindiscover.Candidate
}

func (f *fakeYTDiscoverer) Discover(_ context.Context, spec bindiscover.Spec) []bindiscover.Candidate {
	f.gotSpec = spec
	return f.cands
}

func TestDiscoverYTDLPAndFFmpegWith(t *testing.T) {
	fd := &fakeYTDiscoverer{
		cands: []bindiscover.Candidate{
			{Path: "/usr/local/bin/yt-dlp", Source: bindiscover.SourceHomebrew, Version: "2025.02.01"},
		},
	}
	cands := DiscoverYTDLPWith(context.Background(), fd, "/custom/yt-dlp", "/shared", "/data", true)
	if len(cands) != 1 || cands[0].Version != "2025.02.01" {
		t.Fatalf("unexpected yt-dlp candidates: %+v", cands)
	}
	if len(fd.gotSpec.Names) != 1 || fd.gotSpec.Names[0] != "yt-dlp" {
		t.Fatalf("expected Names=[yt-dlp], got %v", fd.gotSpec.Names)
	}

	fd2 := &fakeYTDiscoverer{
		cands: []bindiscover.Candidate{
			{Path: "/usr/local/bin/ffmpeg", Source: bindiscover.SourceSystem, Version: "7.1"},
		},
	}
	ff := DiscoverFFmpegWith(context.Background(), fd2, "", "/shared", "/data", true)
	if len(ff) != 1 || ff[0].Version != "7.1" {
		t.Fatalf("unexpected ffmpeg candidates: %+v", ff)
	}
	if len(fd2.gotSpec.Names) != 1 || fd2.gotSpec.Names[0] != "ffmpeg" {
		t.Fatalf("expected Names=[ffmpeg], got %v", fd2.gotSpec.Names)
	}
}

func TestBuildCommandStringRedactsURLTokens(t *testing.T) {
	cmd := BuildCommandString(CommandOptions{
		URL:         "https://user:pass@example.com/watch?v=123&token=secret999",
		CookiesFile: "/tmp/cookies.txt",
		ProxyURL:    "http://proxyuser:proxypass@127.0.0.1:8888",
	})
	if strings.Contains(cmd, "secret999") || strings.Contains(cmd, "user:pass") || strings.Contains(cmd, "proxypass") || strings.Contains(cmd, "/tmp/cookies.txt") {
		t.Fatalf("expected secrets and query tokens redacted from BuildCommandString, got %s", cmd)
	}
}
