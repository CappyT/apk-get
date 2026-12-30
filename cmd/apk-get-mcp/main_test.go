// SPDX-License-Identifier: GPL-3.0-or-later

package main

import (
	"context"
	"strings"
	"testing"

	"github.com/CappyT/apk-get/internal/play"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

func TestClientForLocaleCacheAndValidation(t *testing.T) {
	base := play.NewClient(play.Options{Locale: "en-US"})
	s := &Server{client: base}

	c, err := s.clientForLocale("")
	if err != nil || c != base {
		t.Fatalf("empty locale = %v, %v; want base client", c, err)
	}
	it, err := s.clientForLocale("it-IT")
	if err != nil {
		t.Fatal(err)
	}
	if it == base || it.Locale.BCP47() != "it-IT" {
		t.Fatalf("it client = %+v", it)
	}
	if it.HTTP.Transport != base.HTTP.Transport {
		t.Fatal("locale client does not share transport")
	}
	itAgain, err := s.clientForLocale("it_IT")
	if err != nil || itAgain != it {
		t.Fatalf("locale client not cached: %v, %v", itAgain, err)
	}
	zh, err := s.clientForLocale("zh-Hant-TW")
	if err != nil || zh.Locale.BCP47() != "zh-Hant-TW" {
		t.Fatalf("zh-Hant-TW client = %+v, %v", zh, err)
	}
	for _, invalid := range []string{"-", "_", "en--US", "en US", "e", "en-USA"} {
		if _, err := s.clientForLocale(invalid); err == nil {
			t.Fatalf("locale %q accepted", invalid)
		}
	}
}

func TestHandlersRejectBadInput(t *testing.T) {
	s := &Server{client: play.NewClient(play.Options{})}
	ctx := context.Background()
	if _, _, err := s.search(ctx, nil, SearchInput{Query: "firefox", Locale: "_"}); err == nil {
		t.Fatal("search accepted invalid locale")
	}
	if _, _, err := s.appInfo(ctx, nil, DeviceRefInput{PackageName: "../escaped"}); err == nil {
		t.Fatal("appInfo accepted invalid package")
	}
	if _, _, err := s.files(ctx, nil, DeviceRefInput{PackageName: "com.example", Locale: "-"}); err == nil {
		t.Fatal("files accepted invalid locale")
	}
	if _, _, err := s.download(ctx, nil, DownloadInput{PackageName: "../escaped"}); err == nil {
		t.Fatal("download accepted invalid package")
	}
	if _, _, err := s.download(ctx, nil, DownloadInput{PackageName: "com.example", Locale: "en--US"}); err == nil {
		t.Fatal("download accepted invalid locale")
	}
}

func TestTruncateDescription(t *testing.T) {
	short := "short"
	if got := truncateDescription(short); got != short {
		t.Fatalf("short truncated: %q", got)
	}
	long := strings.Repeat("a", maxDescriptionChars+50)
	got := truncateDescription(long)
	if !strings.HasSuffix(got, "\n...[truncated]") {
		t.Fatalf("missing truncation marker")
	}
	if len([]rune(strings.TrimSuffix(got, "\n...[truncated]"))) != maxDescriptionChars {
		t.Fatalf("truncated length = %d", len([]rune(got)))
	}
}

func TestRecoverHandler(t *testing.T) {
	wrapped := recoverHandler(func(context.Context, *mcp.CallToolRequest, SearchInput) (*mcp.CallToolResult, SearchOutput, error) {
		panic("boom")
	})
	_, _, err := wrapped(context.Background(), nil, SearchInput{})
	if err == nil || !strings.Contains(err.Error(), "internal error: boom") {
		t.Fatalf("panic was not converted to error: %v", err)
	}
}
