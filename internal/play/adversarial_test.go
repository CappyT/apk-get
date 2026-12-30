// SPDX-License-Identifier: GPL-3.0-or-later

package play

import (
	"context"
	"encoding/base64"
	"errors"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	pbv1 "github.com/CappyT/apk-get/internal/play/pb/v1"
	pbv2 "github.com/CappyT/apk-get/internal/play/pb/v2"
	"google.golang.org/protobuf/proto"
)

func TestLeaderCancellationDoesNotFailWaiters(t *testing.T) {
	var calls atomic.Int32
	firstEntered := make(chan struct{})
	var once sync.Once
	rt := roundTripFunc(func(req *http.Request) (*http.Response, error) {
		switch {
		case strings.HasSuffix(req.URL.Path, "/checkin"):
			n := calls.Add(1)
			if n == 1 {
				once.Do(func() { close(firstEntered) })
				<-req.Context().Done()
				return nil, req.Context().Err()
			}
			body, _ := proto.Marshal(&pbv1.AndroidCheckinResponse{AndroidId: proto.Uint64(uint64(n))})
			return httpResponse(http.StatusOK, body), nil
		case strings.HasSuffix(req.URL.Path, "/fdfe/uploadDeviceConfig"):
			body, _ := proto.Marshal(&pbv1.ResponseWrapper{
				Payload: &pbv1.Payload{UploadDeviceConfigResponse: &pbv1.UploadDeviceConfigResponse{
					UploadDeviceConfigToken: proto.String("cfg"),
				}},
			})
			return httpResponse(http.StatusOK, body), nil
		default:
			return nil, errors.New("unexpected request " + req.URL.Path)
		}
	})
	c := testClient(rt)
	device := DefaultDevice()

	leaderCtx, cancel := context.WithTimeout(context.Background(), 80*time.Millisecond)
	defer cancel()
	leaderErr := make(chan error, 1)
	go func() {
		_, err := c.sessionFor(leaderCtx, device)
		leaderErr <- err
	}()
	<-firstEntered

	type waiterResult struct {
		s   *Session
		err error
	}
	waiter := make(chan waiterResult, 1)
	go func() {
		ctx, wcancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer wcancel()
		s, err := c.sessionFor(ctx, device)
		waiter <- waiterResult{s: s, err: err}
	}()

	if err := <-leaderErr; !errors.Is(err, context.DeadlineExceeded) && !errors.Is(err, context.Canceled) {
		t.Fatalf("leader error = %v, want context deadline/canceled", err)
	}
	select {
	case res := <-waiter:
		if res.err != nil {
			t.Fatalf("waiter inherited leader cancellation: %v", res.err)
		}
		if res.s.GsfID != "2" || res.s.DeviceConfigToken != "cfg" {
			t.Fatalf("waiter session = %+v", res.s)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("waiter did not finish")
	}
	if calls.Load() != 2 {
		t.Fatalf("checkin calls = %d, want 2 (leader + new leader)", calls.Load())
	}
}

func TestDownloadRejectsSymlinkEscape(t *testing.T) {
	outside := t.TempDir()
	destRoot := t.TempDir()
	if err := os.Symlink(outside, filepath.Join(destRoot, "com.example")); err != nil {
		t.Skipf("symlink unavailable: %v", err)
	}
	rt := deliveryTransport(t, &pbv2.AppDelivery{
		DownloadUrl:       "https://example.invalid/base",
		DownloadSize:      1,
		ServedVersionCode: 1,
	})
	c := seededClient(rt, DefaultDevice())
	_, err := c.Download(context.Background(), DownloadOptions{
		PackageName: "com.example",
		Arch:        "arm64-v8a",
		Destination: destRoot,
		VersionCode: 1,
		OfferType:   1,
	})
	if err == nil || !strings.Contains(err.Error(), "escapes destination") {
		t.Fatalf("error = %v, want destination escape rejection", err)
	}
	entries, _ := os.ReadDir(outside)
	if len(entries) != 0 {
		t.Fatalf("wrote outside destination through symlink: %v", entries)
	}
}

func TestHTTPErrorBodiesRedactedAndBounded(t *testing.T) {
	const secret = "SECRET-AAS-TOKEN"
	rt := roundTripFunc(func(req *http.Request) (*http.Response, error) {
		body := "denied for " + req.URL.String() + " Authorization: Bearer " + secret
		return httpResponse(http.StatusForbidden, []byte(body)), nil
	})
	c := testClient(rt)
	_, _, err := c.do(context.Background(), http.MethodPost, authURL, url.Values{"Token": {secret}}, nil, nil, "", "")
	if err == nil {
		t.Fatal("expected error")
	}
	msg := err.Error()
	if strings.Contains(msg, secret) {
		t.Fatalf("do error leaked secret: %s", msg)
	}
	if !strings.Contains(msg, "REDACTED") {
		t.Fatalf("do error was not redacted: %s", msg)
	}

	dl := testClient(rt)
	dl.downloadHTTP = &http.Client{Transport: rt}
	dir := t.TempDir()
	dest := filepath.Join(dir, "base.apk")
	f := File{Name: "base.apk", URL: "https://dl.example/base?dtok=" + secret + "&sig=xyz", Size: 1}
	if _, err := dl.downloadOne(context.Background(), DefaultDevice(), &Delivery{}, f, dest); err == nil {
		t.Fatal("expected download error")
	} else if strings.Contains(err.Error(), secret) {
		t.Fatalf("download error leaked secret: %v", err)
	}
	entries, _ := os.ReadDir(dir)
	if len(entries) != 0 {
		t.Fatalf("temp files left after failed download: %v", entries)
	}

	huge := []byte(strings.Repeat("x", 100_000) + " ?dtok=" + secret)
	wrt := roundTripFunc(func(req *http.Request) (*http.Response, error) {
		return httpResponse(http.StatusInternalServerError, huge), nil
	})
	wc := testClient(wrt)
	if _, err := wc.batchExecute(context.Background(), []string{"[]"}); err == nil {
		t.Fatal("expected web error")
	} else if len(err.Error()) > 500 || strings.Contains(err.Error(), secret) {
		t.Fatalf("web error unbounded or leaking: len=%d", len(err.Error()))
	}
}

func TestDeliveryHashLengthValidation(t *testing.T) {
	short := base64.RawURLEncoding.EncodeToString([]byte("abc"))
	if _, err := mapDeliveryV2("com.example", 1, &pbv2.AppDelivery{
		DownloadUrl: "https://example.invalid/a",
		Sha1:        short,
	}); err == nil {
		t.Fatal("mapDeliveryV2 accepted a 3-byte sha1")
	}
	if _, err := mapDeliveryV2("com.example", 1, &pbv2.AppDelivery{
		DownloadUrl: "https://example.invalid/a",
		Sha1:        base64.RawURLEncoding.EncodeToString(make([]byte, 20)),
		Sha256Hash:  short,
	}); err == nil {
		t.Fatal("mapDeliveryV2 accepted a 3-byte sha256")
	}
	if _, err := mapDeliveryV1("com.example", 1, &pbv1.AndroidAppDeliveryData{
		DownloadUrl: proto.String("https://example.invalid/a"),
		Md5:         proto.String(base64.RawURLEncoding.EncodeToString(make([]byte, 20))),
	}); err == nil {
		t.Fatal("mapDeliveryV1 accepted a 20-byte md5")
	}
}

func TestLocaleScriptHeadersAndCheckin(t *testing.T) {
	loc, err := ValidateLocale("zh-Hant-TW")
	if err != nil {
		t.Fatal(err)
	}
	if loc.Script != "Hant" || loc.Country != "TW" || loc.BCP47() != "zh-Hant-TW" ||
		loc.JavaString() != "zh_TW_#Hant" || loc.UserLanguagesString() != "zh_TW" {
		t.Fatalf("locale = %+v bcp47=%q java=%q userlangs=%q", loc, loc.BCP47(), loc.JavaString(), loc.UserLanguagesString())
	}
	device := DefaultDevice()
	s := &Session{
		Device:            device,
		Locale:            loc,
		AdditionalLocales: []Locale{{Language: "it", Country: "IT"}},
		GsfID:             "1",
	}
	anon, err := anonymousHeaders(s, "")
	if err != nil {
		t.Fatal(err)
	}
	if anon["accept-language"] != "zh-Hant-TW" || anon["x-dfe-userlanguages"] != "zh-Hant-TW,it-IT" {
		t.Fatalf("anonymous locale headers = %q / %q", anon["accept-language"], anon["x-dfe-userlanguages"])
	}
	dfe := dfeHeaders(s)
	if dfe["Accept-Language"] != "zh-Hant-TW" || dfe["X-DFE-UserLanguages"] != "zh_TW,it_IT" {
		t.Fatalf("dfe locale headers = %q / %q", dfe["Accept-Language"], dfe["X-DFE-UserLanguages"])
	}
	if got := buildCheckinRequest(device, loc).GetLocale(); got != "zh_TW_#Hant" {
		t.Fatalf("checkin locale = %q", got)
	}

	zhOnly, err := ValidateLocale("zh-Hant")
	if err != nil {
		t.Fatal(err)
	}
	if zhOnly.BCP47() != "zh-Hant" || zhOnly.Country != "" || zhOnly.JavaString() != "zh_#Hant" || zhOnly.UserLanguagesString() != "zh" {
		t.Fatalf("zh-Hant = %+v bcp47=%q java=%q", zhOnly, zhOnly.BCP47(), zhOnly.JavaString())
	}
}

func TestAuthTokenFromAASRequest(t *testing.T) {
	var (
		gotMethod string
		gotQuery  url.Values
		gotHeader http.Header
	)
	rt := roundTripFunc(func(req *http.Request) (*http.Response, error) {
		gotMethod = req.Method
		gotQuery = req.URL.Query()
		gotHeader = req.Header.Clone()
		return httpResponse(http.StatusOK, []byte("Auth=PLAY-TOKEN\nExpires=3600\n")), nil
	})
	c := testClient(rt)
	s := &Session{
		Device:   DefaultDevice(),
		Locale:   Locale{Language: "en", Country: "US"},
		GsfID:    "abc",
		Email:    "user@example.com",
		AASToken: "AAS-SECRET",
	}
	token, err := c.authTokenFromAAS(context.Background(), s)
	if err != nil || token != "PLAY-TOKEN" {
		t.Fatalf("authTokenFromAAS = %q, %v", token, err)
	}
	if gotMethod != http.MethodPost {
		t.Fatalf("method = %q", gotMethod)
	}
	for k, want := range map[string]string{
		"Token":          "AAS-SECRET",
		"Email":          "user@example.com",
		"service":        "oauth2:https://www.googleapis.com/auth/googleplay",
		"app":            "com.android.vending",
		"androidId":      "abc",
		"device_country": "us",
		"lang":           "en",
	} {
		if got := gotQuery.Get(k); got != want {
			t.Fatalf("query %s = %q, want %q", k, got, want)
		}
	}
	if gotHeader.Get("app") != "com.google.android.gms" || gotHeader.Get("device") != "abc" {
		t.Fatalf("headers app=%q device=%q", gotHeader.Get("app"), gotHeader.Get("device"))
	}
}

func TestDeviceCacheDeepCopy(t *testing.T) {
	d, ok := DeviceByID("px_9a")
	if !ok {
		t.Fatal("px_9a missing")
	}
	d.Platforms[0] = "mutated"
	d.Props["Build.MODEL"] = "mutated"
	again, _ := DeviceByID("px_9a")
	if again.Platforms[0] != "arm64-v8a" || again.Props["Build.MODEL"] == "mutated" {
		t.Fatalf("DeviceByID exposed cache internals: %v %q", again.Platforms, again.Props["Build.MODEL"])
	}
	for i := range LoadDevices() {
		list := LoadDevices()
		if list[i].ID == "px_9a" {
			list[i].Platforms[0] = "mutated2"
			list[i].Props["Build.MODEL"] = "mutated2"
		}
	}
	third, _ := DeviceByID("px_9a")
	if third.Platforms[0] != "arm64-v8a" || third.Props["Build.MODEL"] == "mutated2" {
		t.Fatalf("LoadDevices exposed cache internals: %v %q", third.Platforms, third.Props["Build.MODEL"])
	}
}
