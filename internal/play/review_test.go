// SPDX-License-Identifier: GPL-3.0-or-later

package play

import (
	"bytes"
	"context"
	"crypto/sha1"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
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

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func httpResponse(status int, body []byte) *http.Response {
	return &http.Response{
		StatusCode: status,
		Status:     http.StatusText(status),
		Header:     make(http.Header),
		Body:       io.NopCloser(bytes.NewReader(body)),
	}
}

func testClient(rt http.RoundTripper) *Client {
	return &Client{
		HTTP:         &http.Client{Transport: rt},
		downloadHTTP: &http.Client{Transport: http.DefaultTransport},
		Locale:       Locale{Language: "en", Country: "US"},
		sessions:     map[string]*Session{},
		inflight:     map[string]*sessionFlight{},
	}
}

func seededClient(rt http.RoundTripper, device DeviceProfile) *Client {
	c := testClient(rt)
	s := &Session{Device: device, Locale: c.Locale, GsfID: "1", mintedAt: time.Now()}
	s.cacheKey = c.sessionKey(device)
	s.origin = s
	c.sessions[s.cacheKey] = s
	return c
}

func deliveryTransport(t *testing.T, appDelivery *pbv2.AppDelivery) http.RoundTripper {
	t.Helper()
	body, err := proto.Marshal(&pbv2.PlayResponse{
		Payload: &pbv2.Payload{
			DeliveryResponse: &pbv2.DeliveryResponse{Status: 1, AppDelivery: appDelivery},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	return roundTripFunc(func(req *http.Request) (*http.Response, error) {
		if strings.HasSuffix(req.URL.Path, "/fdfe/delivery") {
			return httpResponse(http.StatusOK, body), nil
		}
		return nil, errors.New("unexpected request " + req.URL.Path)
	})
}

func TestValidateLocale(t *testing.T) {
	valid := []struct {
		in      string
		lang    string
		script  string
		country string
		bcp47   string
	}{
		{"", "en", "", "US", "en-US"},
		{"en-US", "en", "", "US", "en-US"},
		{"en_US", "en", "", "US", "en-US"},
		{"it", "it", "", "US", "it-US"},
		{"fil-PH", "fil", "", "PH", "fil-PH"},
		{"zh-Hant-TW", "zh", "Hant", "TW", "zh-Hant-TW"},
		{"zh_Hant_TW", "zh", "Hant", "TW", "zh-Hant-TW"},
		{"zh-Hant", "zh", "Hant", "", "zh-Hant"},
		{"sr-Latn-RS", "sr", "Latn", "RS", "sr-Latn-RS"},
		{"es-419", "es", "", "419", "es-419"},
		{"pt-BR", "pt", "", "BR", "pt-BR"},
	}
	for _, tc := range valid {
		loc, err := ValidateLocale(tc.in)
		if err != nil {
			t.Fatalf("ValidateLocale(%q) error: %v", tc.in, err)
		}
		if loc.Language != tc.lang || loc.Script != tc.script || loc.Country != tc.country || loc.BCP47() != tc.bcp47 {
			t.Fatalf("ValidateLocale(%q) = %+v (%s), want %s/%s/%s (%s)", tc.in, loc, loc.BCP47(), tc.lang, tc.script, tc.country, tc.bcp47)
		}
		if got := ParseLocale(tc.in); got != loc {
			t.Fatalf("ParseLocale(%q) = %+v, want %+v", tc.in, got, loc)
		}
	}

	invalid := []string{
		"-", "_", "en-", "-en", "_en", "en_", "en--US", "en__US", "en-_US",
		"en US", " en-US", "en-US ", "en\tUS", "e", "engl", "123",
		"en-U", "en-USA", "en-12", "en-1234", "en-US-extra", "en/IT", "en.US",
		"zh-Hant-TW-x", "zh-Hant-TW-", "zh-Hant-12", "zh-Hant-419-extra",
	}
	for _, in := range invalid {
		if _, err := ValidateLocale(in); err == nil {
			t.Fatalf("ValidateLocale(%q) accepted invalid locale", in)
		}
		if got := ParseLocale(in); got != (Locale{Language: "en", Country: "US"}) {
			t.Fatalf("ParseLocale(%q) = %+v, want en-US fallback", in, got)
		}
	}
}

func TestNormalizeCertHashPassThrough(t *testing.T) {
	const b64 = "kg9Idqale0pqL0zK9l99Kc4m_yw"
	cases := map[string]string{
		b64:              b64,
		"  " + b64 + " ": b64,
		"":               "",
		"   ":            "",
		"0123456789abcdef0123456789abcdef01234567": "0123456789abcdef0123456789abcdef01234567",
	}
	for in, want := range cases {
		if got := normalizeCertHash(in); got != want {
			t.Fatalf("normalizeCertHash(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestDecodeHashAndMalformedDeliveryHash(t *testing.T) {
	raw := bytes.Repeat([]byte{0xab}, 20)
	got, err := decodeHashB64(base64.RawURLEncoding.EncodeToString(raw))
	if err != nil || got != hex.EncodeToString(raw) {
		t.Fatalf("decodeHashB64 valid = %q, %v", got, err)
	}
	if got, err := decodeHashB64(""); err != nil || got != "" {
		t.Fatalf("decodeHashB64 empty = %q, %v", got, err)
	}
	if _, err := decodeHashB64("!!!not-base64!!!"); err == nil {
		t.Fatal("decodeHashB64 accepted malformed input")
	}

	_, err = mapDeliveryV2("com.example", 1, &pbv2.AppDelivery{DownloadUrl: "https://example.invalid/a", Sha1: "!!!bad!!!"})
	var pe *PlayError
	if !errors.As(err, &pe) || pe.Kind != "malformed response" {
		t.Fatalf("mapDeliveryV2 malformed hash = %v, want PlayError", err)
	}
	_, err = mapDeliveryV1("com.example", 1, &pbv1.AndroidAppDeliveryData{
		DownloadUrl: proto.String("https://example.invalid/a"),
		Sha256:      proto.String("!!!bad!!!"),
	})
	if !errors.As(err, &pe) || pe.Kind != "malformed response" {
		t.Fatalf("mapDeliveryV1 malformed hash = %v, want PlayError", err)
	}
}

func TestDeliveryJSONHidesCookiesAndSignedURL(t *testing.T) {
	d := &Delivery{
		PackageName: "com.example",
		VersionCode: 1,
		Cookies:     map[string]string{"secret": "cookie-value"},
		Files: []File{{
			Name: "base.apk",
			Type: "base",
			URL:  "https://example.invalid/download?dtok=secret-token",
			Size: 3,
			SHA1: "abc",
		}},
	}
	raw, err := json.Marshal(d)
	if err != nil {
		t.Fatal(err)
	}
	text := string(raw)
	for _, secret := range []string{"cookie-value", "secret-token", "dtok", "example.invalid"} {
		if strings.Contains(text, secret) {
			t.Fatalf("delivery JSON leaked %q: %s", secret, text)
		}
	}
	if !strings.Contains(text, "base.apk") || !strings.Contains(text, "abc") {
		t.Fatalf("delivery JSON lost public fields: %s", text)
	}
}

func TestTransportErrorSanitized(t *testing.T) {
	const secret = "super-secret-token"
	failing := roundTripFunc(func(req *http.Request) (*http.Response, error) {
		return nil, &url.Error{Op: req.Method, URL: req.URL.String(), Err: errors.New("dial tcp: connection refused")}
	})
	c := testClient(failing)
	_, _, err := c.do(context.Background(), http.MethodPost, authURL, url.Values{"Token": {secret}}, nil, nil, "", "")
	if err == nil {
		t.Fatal("expected error")
	}
	msg := err.Error()
	if strings.Contains(msg, secret) || strings.Contains(msg, "Token=") {
		t.Fatalf("error leaked secret: %s", msg)
	}
	if !strings.Contains(msg, "/auth") || !strings.Contains(msg, "connection refused") {
		t.Fatalf("error lost safe context: %s", msg)
	}

	dir := t.TempDir()
	dest := filepath.Join(dir, "base.apk")
	dc := &Client{downloadHTTP: &http.Client{Transport: failing}}
	f := File{Name: "base.apk", URL: "https://example.invalid/download?dtok=" + secret, Size: 1}
	if _, err := dc.downloadOne(context.Background(), DefaultDevice(), &Delivery{}, f, dest); err == nil {
		t.Fatal("expected download error")
	} else if strings.Contains(err.Error(), secret) || strings.Contains(err.Error(), "dtok=") {
		t.Fatalf("download error leaked secret: %v", err)
	} else if !strings.Contains(err.Error(), "/download") {
		t.Fatalf("download error lost path: %v", err)
	}
	if _, err := os.Stat(dest); !os.IsNotExist(err) {
		t.Fatalf("destination exists after failed download: %v", err)
	}
	entries, _ := os.ReadDir(dir)
	if len(entries) != 0 {
		t.Fatalf("temp files left after failed download: %v", entries)
	}
}

func TestPurchaseErrorHandling(t *testing.T) {
	s := &Session{Device: DefaultDevice(), Locale: Locale{Language: "en", Country: "US"}, AuthToken: "tok"}

	successBody, _ := proto.Marshal(&pbv1.ResponseWrapper{
		Payload: &pbv1.Payload{BuyResponse: &pbv1.BuyResponse{EncodedDeliveryToken: proto.String("dtok-ok")}},
	})
	cases := []struct {
		name    string
		status  int
		body    []byte
		wantErr bool
		check   func(error) bool
	}{
		{"paid 400 swallowed", http.StatusBadRequest, []byte("paid app"), false, nil},
		{"401 propagated", http.StatusUnauthorized, []byte("unauthorized"), true, nil},
		{"403 propagated", http.StatusForbidden, []byte("forbidden"), true, nil},
		{"429 propagated", http.StatusTooManyRequests, []byte("rate limited"), true, nil},
		{"500 propagated", http.StatusInternalServerError, []byte("server error"), true, nil},
		{"success", http.StatusOK, successBody, false, nil},
		{"malformed 200", http.StatusOK, []byte("not protobuf"), true, func(err error) bool {
			var pe *PlayError
			return errors.As(err, &pe) && pe.Kind == "malformed response"
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var calls atomic.Int32
			rt := roundTripFunc(func(req *http.Request) (*http.Response, error) {
				calls.Add(1)
				return httpResponse(tc.status, tc.body), nil
			})
			c := testClient(rt)
			token, err := c.purchaseAuthenticated(context.Background(), s, "com.example", 1, 1, "")
			if tc.wantErr {
				if err == nil {
					t.Fatalf("expected error, got token %q", token)
				}
				if tc.check != nil && !tc.check(err) {
					t.Fatalf("error failed check: %v", err)
				}
				return
			}
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if tc.status == http.StatusOK && token != "dtok-ok" {
				t.Fatalf("token = %q, want dtok-ok", token)
			}
			if tc.status != http.StatusOK && token != "" {
				t.Fatalf("token = %q, want empty", token)
			}
		})
	}

	t.Run("transport error propagated", func(t *testing.T) {
		rt := roundTripFunc(func(req *http.Request) (*http.Response, error) {
			return nil, &url.Error{Op: req.Method, URL: req.URL.String(), Err: errors.New("connection reset")}
		})
		c := testClient(rt)
		if _, err := c.purchaseAuthenticated(context.Background(), s, "com.example", 1, 1, ""); err == nil {
			t.Fatal("expected transport error")
		}
	})
	t.Run("context error propagated", func(t *testing.T) {
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		rt := roundTripFunc(func(req *http.Request) (*http.Response, error) {
			return nil, req.Context().Err()
		})
		c := testClient(rt)
		if _, err := c.purchaseAuthenticated(ctx, s, "com.example", 1, 1, ""); !errors.Is(err, context.Canceled) {
			t.Fatalf("error = %v, want context.Canceled", err)
		}
	})
}

func TestSessionSingleFlightAndAdditionalLocales(t *testing.T) {
	var checkins, uploads atomic.Int32
	rt := roundTripFunc(func(req *http.Request) (*http.Response, error) {
		switch {
		case strings.HasSuffix(req.URL.Path, "/checkin"):
			checkins.Add(1)
			time.Sleep(30 * time.Millisecond)
			body, _ := proto.Marshal(&pbv1.AndroidCheckinResponse{
				AndroidId:                     proto.Uint64(0xabc),
				DeviceCheckinConsistencyToken: proto.String("cons"),
			})
			return httpResponse(http.StatusOK, body), nil
		case strings.HasSuffix(req.URL.Path, "/fdfe/uploadDeviceConfig"):
			uploads.Add(1)
			time.Sleep(30 * time.Millisecond)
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

	const n = 8
	var wg sync.WaitGroup
	errs := make(chan error, n)
	sessions := make(chan *Session, n)
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			s, err := c.sessionFor(ctx, device)
			if err != nil {
				errs <- err
				return
			}
			sessions <- s
		}()
	}
	wg.Wait()
	close(errs)
	close(sessions)
	for err := range errs {
		t.Fatalf("sessionFor error: %v", err)
	}
	for s := range sessions {
		if s.GsfID != "abc" || s.DeviceConfigToken != "cfg" {
			t.Fatalf("unexpected session: %+v", s)
		}
	}
	if checkins.Load() != 1 || uploads.Load() != 1 {
		t.Fatalf("checkins=%d uploads=%d, want 1 and 1", checkins.Load(), uploads.Load())
	}

	c.AdditionalLocales = []Locale{{Language: "it", Country: "IT"}}
	s, err := c.sessionFor(context.Background(), device)
	if err != nil {
		t.Fatal(err)
	}
	if len(s.AdditionalLocales) != 1 || s.AdditionalLocales[0].BCP47() != "it-IT" {
		t.Fatalf("cached session AdditionalLocales = %+v", s.AdditionalLocales)
	}
	if checkins.Load() != 1 {
		t.Fatalf("cache hit minted again: checkins=%d", checkins.Load())
	}
}

func TestSessionForHonorsContext(t *testing.T) {
	release := make(chan struct{})
	rt := roundTripFunc(func(req *http.Request) (*http.Response, error) {
		if strings.HasSuffix(req.URL.Path, "/checkin") {
			<-release
			body, _ := proto.Marshal(&pbv1.AndroidCheckinResponse{AndroidId: proto.Uint64(1)})
			return httpResponse(http.StatusOK, body), nil
		}
		body, _ := proto.Marshal(&pbv1.ResponseWrapper{
			Payload: &pbv1.Payload{UploadDeviceConfigResponse: &pbv1.UploadDeviceConfigResponse{UploadDeviceConfigToken: proto.String("cfg")}},
		})
		return httpResponse(http.StatusOK, body), nil
	})
	c := testClient(rt)
	device := DefaultDevice()

	leaderDone := make(chan error, 1)
	go func() {
		_, err := c.sessionFor(context.Background(), device)
		leaderDone <- err
	}()
	// Wait until the leader is inside checkin.
	deadline := time.Now().Add(2 * time.Second)
	for {
		c.mu.Lock()
		inFlight := len(c.inflight) > 0
		c.mu.Unlock()
		if inFlight {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("leader did not start")
		}
		time.Sleep(5 * time.Millisecond)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Millisecond)
	defer cancel()
	if _, err := c.sessionFor(ctx, device); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("waiter error = %v, want context.DeadlineExceeded", err)
	}
	close(release)
	if err := <-leaderDone; err != nil {
		t.Fatalf("leader error: %v", err)
	}
}

func TestGetItemsAuthRetryInvalidatesSession(t *testing.T) {
	var checkins, getItemsCalls atomic.Int32
	rt := roundTripFunc(func(req *http.Request) (*http.Response, error) {
		switch {
		case strings.HasSuffix(req.URL.Path, "/checkin"):
			checkins.Add(1)
			body, _ := proto.Marshal(&pbv1.AndroidCheckinResponse{AndroidId: proto.Uint64(uint64(checkins.Load()))})
			return httpResponse(http.StatusOK, body), nil
		case strings.HasSuffix(req.URL.Path, "/fdfe/uploadDeviceConfig"):
			body, _ := proto.Marshal(&pbv1.ResponseWrapper{
				Payload: &pbv1.Payload{UploadDeviceConfigResponse: &pbv1.UploadDeviceConfigResponse{UploadDeviceConfigToken: proto.String("cfg")}},
			})
			return httpResponse(http.StatusOK, body), nil
		case strings.HasSuffix(req.URL.Path, "/fdfe/getItems"):
			if getItemsCalls.Add(1) == 1 {
				return httpResponse(http.StatusUnauthorized, []byte("expired")), nil
			}
			body, _ := proto.Marshal(&pbv2.ItemResponse{})
			return httpResponse(http.StatusOK, body), nil
		default:
			return nil, errors.New("unexpected request " + req.URL.Path)
		}
	})
	c := testClient(rt)
	if _, err := c.DetailsForDevice(context.Background(), DefaultDevice(), []string{"com.example"}); err != nil {
		t.Fatalf("DetailsForDevice error: %v", err)
	}
	if checkins.Load() != 2 || getItemsCalls.Load() != 2 {
		t.Fatalf("checkins=%d getItems=%d, want 2 and 2", checkins.Load(), getItemsCalls.Load())
	}
}

func TestDeliveryAuthRetryInvalidatesSession(t *testing.T) {
	var checkins, deliveryCalls atomic.Int32
	okBody, _ := proto.Marshal(&pbv2.PlayResponse{
		Payload: &pbv2.Payload{DeliveryResponse: &pbv2.DeliveryResponse{
			Status: 1,
			AppDelivery: &pbv2.AppDelivery{
				DownloadUrl:  "https://example.invalid/base",
				DownloadSize: 1,
			},
		}},
	})
	rt := roundTripFunc(func(req *http.Request) (*http.Response, error) {
		switch {
		case strings.HasSuffix(req.URL.Path, "/checkin"):
			checkins.Add(1)
			body, _ := proto.Marshal(&pbv1.AndroidCheckinResponse{AndroidId: proto.Uint64(uint64(checkins.Load()))})
			return httpResponse(http.StatusOK, body), nil
		case strings.HasSuffix(req.URL.Path, "/fdfe/uploadDeviceConfig"):
			body, _ := proto.Marshal(&pbv1.ResponseWrapper{
				Payload: &pbv1.Payload{UploadDeviceConfigResponse: &pbv1.UploadDeviceConfigResponse{UploadDeviceConfigToken: proto.String("cfg")}},
			})
			return httpResponse(http.StatusOK, body), nil
		case strings.HasSuffix(req.URL.Path, "/fdfe/delivery"):
			if deliveryCalls.Add(1) == 1 {
				return httpResponse(http.StatusForbidden, []byte("forbidden")), nil
			}
			return httpResponse(http.StatusOK, okBody), nil
		default:
			return nil, errors.New("unexpected request " + req.URL.Path)
		}
	})
	c := testClient(rt)
	d, err := c.ResolveDelivery(context.Background(), DefaultDevice(), "com.example", 1, 1, "", "")
	if err != nil {
		t.Fatalf("ResolveDelivery error: %v", err)
	}
	if len(d.Files) != 1 {
		t.Fatalf("files = %d, want 1", len(d.Files))
	}
	if checkins.Load() != 2 || deliveryCalls.Load() != 2 {
		t.Fatalf("checkins=%d delivery=%d, want 2 and 2", checkins.Load(), deliveryCalls.Load())
	}
}

func TestDeviceCacheConcurrentAndCopy(t *testing.T) {
	var wg sync.WaitGroup
	for i := 0; i < 16; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for j := 0; j < 20; j++ {
				devices := LoadDevices()
				if len(devices) < 20 {
					t.Errorf("devices = %d", len(devices))
				}
				if _, ok := DeviceByID("px_9a"); !ok {
					t.Errorf("px_9a missing")
				}
				if d := DefaultDevice(); d.ID != "px_9a" {
					t.Errorf("default device = %s", d.ID)
				}
			}
		}()
	}
	wg.Wait()
	first := LoadDevices()
	if first[0].ID == "mutated" {
		t.Fatal("unexpected initial device")
	}
	first[0] = DeviceProfile{ID: "mutated"}
	second := LoadDevices()
	if second[0].ID == "mutated" {
		t.Fatal("LoadDevices exposed internal slice")
	}
}

func TestMapItemFilesAndSplits(t *testing.T) {
	item := &pbv2.ItemResponse_Item{
		Metadata: &pbv2.ItemResponse_Item_MetadataWrapper{
			PackageName: &pbv2.StringWrapper{Data: "com.example"},
			RegionalMetadata: &pbv2.ItemResponse_RegionalMetadata{
				AppName: &pbv2.StringWrapper{Data: "Example"},
			},
			GenericMetadata: &pbv2.ItemResponse_GenericMetadata{
				VersionInfo: &pbv2.ItemResponse_GenericMetadata_VersionInfo{VersionCode: 123, VersionString: "1.2.3", OfferType: 1},
				ApkMetadataWrapper: &pbv2.ItemResponse_ApkMetadataWrapper{
					Metadata: &pbv2.ItemResponse_ApkMetadataWrapper_ApkMetadata{
						BaseApk: &pbv2.ItemResponse_ApkMetadataWrapper_ApkInfo{Size: 10, VersionCode: 123},
						SplitApks: []*pbv2.ItemResponse_ApkMetadataWrapper_SplitApk{{
							SplitName: "asset_pack",
							Info:      &pbv2.ItemResponse_ApkMetadataWrapper_ApkInfo{Size: 20, VersionCode: 123},
						}},
					},
					MainObb:  &pbv2.ItemResponse_ApkMetadataWrapper_ApkInfo{Size: 30, VersionCode: 7},
					PatchObb: &pbv2.ItemResponse_ApkMetadataWrapper_ApkInfo{Size: 40},
				},
			},
		},
	}
	resp := &pbv2.ItemResponse{Item: []*pbv2.ItemResponse_Item{item}}
	app := mapItem(resp.GetItem()[0])
	if app == nil {
		t.Fatal("mapItem returned nil")
	}
	want := []ItemFile{
		{Name: "com.example.123.apk", Type: "base", Size: 10, VersionCode: 123},
		{Name: "asset_pack.123.apk", Type: "split", Size: 20, VersionCode: 123},
		{Name: "main.7.com.example.obb", Type: "obb", Size: 30, VersionCode: 7},
		{Name: "patch.123.com.example.obb", Type: "patch-obb", Size: 40, VersionCode: 0},
	}
	if len(app.Files) != len(want) {
		t.Fatalf("files = %+v, want %+v", app.Files, want)
	}
	for i := range want {
		if app.Files[i] != want[i] {
			t.Fatalf("file[%d] = %+v, want %+v", i, app.Files[i], want[i])
		}
	}
}

func TestMapWebApp(t *testing.T) {
	in0 := func(v any) []any { return []any{v} }
	appInfo := make([]any, 146)
	appInfo[0] = []any{"Firefox"}
	appInfo[68] = []any{"Mozilla"}
	appInfo[69] = []any{nil, []any{"dev@example.com"}}
	appInfo[72] = []any{[]any{nil, "Long description"}}
	appInfo[73] = []any{[]any{nil, "Short description"}}
	appInfo[79] = []any{[]any{[]any{nil, nil, "Tools"}}}
	appInfo[13] = []any{nil, nil, float64(1000), "1k"}
	appInfo[48] = []any{"Contains ads"}
	appInfo[19] = []any{"$1.99 - $9.99"}
	appInfo[145] = []any{[]any{"Jan 1, 2025"}}
	appInfo[10] = []any{"2020"}
	appInfo[51] = []any{[]any{"4.5", float64(4.5)}, nil, []any{"1M"}}
	offer := []any{nil, []any{[]any{float64(1000000), nil, "$1.99"}}}
	appInfo[57] = in0(in0(in0(in0(offer))))
	appInfo[140] = []any{in0([]any{"1.2.3"}), []any{[]any{[]any{float64(34)}}}}
	appInfo[71] = []any{[]any{
		[]any{
			in0([]any{"sha1-cert"}),
			in0([]any{"sha256-cert"}),
		},
	}}
	payload := []any{nil, []any{nil, nil, appInfo}}

	app := mapWebApp("org.mozilla.firefox", payload)
	if app == nil {
		t.Fatal("mapWebApp returned nil")
	}
	if app.PackageName != "org.mozilla.firefox" || app.DisplayName != "Firefox" || app.DeveloperName != "Mozilla" ||
		app.DeveloperEmail != "dev@example.com" || app.Description != "Long description" ||
		app.ShortDescription != "Short description" || app.CategoryName != "Tools" ||
		app.VersionName != "1.2.3" || app.Installs != 1000 || app.DownloadString != "1k" ||
		!app.ContainsAds || app.InAppPurchases != "$1.99 - $9.99" || app.UpdatedOn != "Jan 1, 2025" ||
		app.ReleasedOn != "2020" || app.Rating.Average != 4.5 || app.Rating.Label != "4.5" ||
		app.Rating.CountLabel != "1M" || app.IsFree || app.Price != "$1.99" || app.TargetSdk != 34 ||
		app.Source != "web" {
		t.Fatalf("mapWebApp fields wrong: %+v", app)
	}
	if len(app.Certificates) != 1 || app.Certificates[0].SHA1 != "sha1-cert" || app.Certificates[0].SHA256 != "sha256-cert" {
		t.Fatalf("mapWebApp certificates wrong: %+v", app.Certificates)
	}
	if mapWebApp("pkg", []any{nil, []any{nil, nil, []any{nil}}}) != nil {
		t.Fatal("mapWebApp should return nil without display name")
	}
}

func TestValidatePackageNameAndDownloadTraversal(t *testing.T) {
	valid := []string{"com.example.app", "org.mozilla.firefox", "a.b", "com.example_1.pkg2"}
	for _, pkg := range valid {
		if err := ValidatePackageName(pkg); err != nil {
			t.Fatalf("ValidatePackageName(%q) error: %v", pkg, err)
		}
	}
	invalid := []string{"", "../escaped", "com/example", "com..example", "1com.example", ".com.example", "com.example.", "com.example-app", "com.example app"}
	for _, pkg := range invalid {
		if err := ValidatePackageName(pkg); err == nil {
			t.Fatalf("ValidatePackageName(%q) accepted invalid package", pkg)
		}
	}

	root := t.TempDir()
	destRoot := filepath.Join(root, "dest")
	escape := filepath.Join(root, "escaped")
	c := &Client{}
	_, err := c.Download(context.Background(), DownloadOptions{PackageName: "../escaped", Destination: destRoot})
	if err == nil {
		t.Fatal("Download accepted traversal package")
	}
	if _, err := os.Stat(escape); !os.IsNotExist(err) {
		t.Fatalf("escaped path was written: %v", err)
	}
	if _, err := os.Stat(destRoot); !os.IsNotExist(err) {
		t.Fatalf("destination was written on validation failure: %v", err)
	}
}

func TestDownloadServedVersionMismatch(t *testing.T) {
	device := DefaultDevice()
	rt := deliveryTransport(t, &pbv2.AppDelivery{
		DownloadUrl:       "https://example.invalid/base",
		DownloadSize:      1,
		ServedVersionCode: 9,
	})
	c := seededClient(rt, device)
	_, err := c.Download(context.Background(), DownloadOptions{
		PackageName: "com.example",
		Arch:        "arm64-v8a",
		Destination: t.TempDir(),
		VersionCode: 5,
		OfferType:   1,
	})
	if err == nil {
		t.Fatal("expected version mismatch error")
	}
	if !strings.Contains(err.Error(), "requested version code 5") || !strings.Contains(err.Error(), "served 9") {
		t.Fatalf("error = %v", err)
	}
}

func TestDownloadResultFlagsAndDeviceArchLabel(t *testing.T) {
	content := []byte("base-content")
	sha1sum := sha1.Sum(content)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/base":
			_, _ = w.Write(content)
		case "/empty":
			// zero-byte hashless split
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()

	device, err := ResolveDevice("nexus_player_x86", "")
	if err != nil {
		t.Fatal(err)
	}
	rt := deliveryTransport(t, &pbv2.AppDelivery{
		DownloadUrl:       server.URL + "/base",
		DownloadSize:      int64(len(content)),
		Sha1:              base64.RawURLEncoding.EncodeToString(sha1sum[:]),
		ServedVersionCode: 7,
		SplitDelivery: []*pbv2.SplitDelivery{{
			Name:         "config.x86",
			DownloadSize: 0,
			DownloadUrl:  server.URL + "/empty",
		}},
	})
	c := seededClient(rt, device)
	res, err := c.Download(context.Background(), DownloadOptions{
		PackageName: "com.example",
		DeviceID:    "nexus_player_x86",
		Destination: t.TempDir(),
		VersionCode: 7,
		OfferType:   1,
	})
	if err != nil {
		t.Fatal(err)
	}
	if res.VersionCode != 7 || res.Arch != "x86" || res.Device != "nexus_player_x86" {
		t.Fatalf("result metadata = %+v", res)
	}
	if filepath.Base(res.Directory) != "7-x86" {
		t.Fatalf("directory = %s", res.Directory)
	}
	if len(res.Files) != 2 {
		t.Fatalf("files = %+v", res.Files)
	}
	base := res.Files[0]
	if base.Name != "base.apk" || !base.Verified || !base.SizeChecked {
		t.Fatalf("base file flags = %+v", base)
	}
	split := res.Files[1]
	if split.Name != "config.x86.apk" || split.Verified || !split.SizeChecked {
		t.Fatalf("split file flags = %+v", split)
	}
	data, err := os.ReadFile(base.Path)
	if err != nil || !bytes.Equal(data, content) {
		t.Fatalf("base content wrong: %q, %v", data, err)
	}
}

func TestDownloadUsesServedVersion(t *testing.T) {
	content := []byte("served")
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write(content)
	}))
	defer server.Close()
	itemResp, _ := proto.Marshal(&pbv2.ItemResponse{Item: []*pbv2.ItemResponse_Item{{
		Metadata: &pbv2.ItemResponse_Item_MetadataWrapper{
			PackageName: &pbv2.StringWrapper{Data: "com.example"},
			RegionalMetadata: &pbv2.ItemResponse_RegionalMetadata{
				AppName: &pbv2.StringWrapper{Data: "Example"},
			},
			GenericMetadata: &pbv2.ItemResponse_GenericMetadata{
				VersionInfo: &pbv2.ItemResponse_GenericMetadata_VersionInfo{VersionCode: 5, VersionString: "1.0", OfferType: 1},
			},
		},
	}}})
	deliveryResp, _ := proto.Marshal(&pbv2.PlayResponse{
		Payload: &pbv2.Payload{DeliveryResponse: &pbv2.DeliveryResponse{
			Status: 1,
			AppDelivery: &pbv2.AppDelivery{
				DownloadUrl:       server.URL + "/base",
				DownloadSize:      int64(len(content)),
				ServedVersionCode: 12,
			},
		}},
	})
	rt := roundTripFunc(func(req *http.Request) (*http.Response, error) {
		switch {
		case strings.HasSuffix(req.URL.Path, "/fdfe/getItems"):
			return httpResponse(http.StatusOK, itemResp), nil
		case strings.HasSuffix(req.URL.Path, "/fdfe/delivery"):
			return httpResponse(http.StatusOK, deliveryResp), nil
		default:
			return nil, errors.New("unexpected request " + req.URL.Path)
		}
	})
	device := DefaultDevice()
	c := seededClient(rt, device)
	res, err := c.Download(context.Background(), DownloadOptions{
		PackageName: "com.example",
		Arch:        "arm64-v8a",
		Destination: t.TempDir(),
	})
	if err != nil {
		t.Fatal(err)
	}
	if res.VersionCode != 12 || filepath.Base(res.Directory) != "12-arm64-v8a" {
		t.Fatalf("result = %+v", res)
	}
	if res.DisplayName != "Example" || res.VersionName != "1.0" {
		t.Fatalf("display metadata = %+v", res)
	}
}

func TestDownloadABIMismatch(t *testing.T) {
	device, err := DeviceForArch("x86")
	if err != nil {
		t.Fatal(err)
	}
	rt := deliveryTransport(t, &pbv2.AppDelivery{
		DownloadUrl:  "https://example.invalid/base",
		DownloadSize: 1,
		SplitDelivery: []*pbv2.SplitDelivery{{
			Name:         "config.arm64_v8a",
			DownloadSize: 1,
			DownloadUrl:  "https://example.invalid/split",
		}},
	})
	c := seededClient(rt, device)
	_, err = c.Download(context.Background(), DownloadOptions{
		PackageName: "com.example",
		Arch:        "x86",
		Destination: t.TempDir(),
		VersionCode: 1,
		OfferType:   1,
	})
	if err == nil {
		t.Fatal("expected ABI mismatch error")
	}
	if !strings.Contains(err.Error(), "config.arm64_v8a.apk") || !strings.Contains(err.Error(), "arm64-v8a") || !strings.Contains(err.Error(), "x86") {
		t.Fatalf("error = %v", err)
	}
}

func TestDownloadOneEdgeCases(t *testing.T) {
	content := []byte("downloaded-bytes")
	sha1sum := sha1.Sum(content)
	sha256sum := sha256.Sum256(content)
	wrong := []byte("wrong-bytes-here")
	var requests atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		switch r.URL.Path {
		case "/good":
			_, _ = w.Write(content)
		case "/wrong":
			_, _ = w.Write(wrong)
		case "/empty":
			// zero bytes
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()
	c := &Client{downloadHTTP: server.Client()}
	device := DefaultDevice()

	t.Run("hash verified success", func(t *testing.T) {
		dir := t.TempDir()
		dest := filepath.Join(dir, "base.apk")
		f := File{Name: "base.apk", URL: server.URL + "/good", Size: int64(len(content)), SHA256: hex.EncodeToString(sha256sum[:])}
		reused, err := c.downloadOne(context.Background(), device, &Delivery{}, f, dest)
		if err != nil || reused {
			t.Fatalf("downloadOne = reused %v, err %v", reused, err)
		}
		data, err := os.ReadFile(dest)
		if err != nil || !bytes.Equal(data, content) {
			t.Fatalf("content = %q, %v", data, err)
		}
	})

	t.Run("existing verified file reused", func(t *testing.T) {
		dir := t.TempDir()
		dest := filepath.Join(dir, "base.apk")
		if err := os.WriteFile(dest, content, 0o644); err != nil {
			t.Fatal(err)
		}
		before := requests.Load()
		f := File{Name: "base.apk", URL: server.URL + "/good", Size: int64(len(content)), SHA256: hex.EncodeToString(sha256sum[:])}
		reused, err := c.downloadOne(context.Background(), device, &Delivery{}, f, dest)
		if err != nil || !reused {
			t.Fatalf("downloadOne = reused %v, err %v", reused, err)
		}
		if requests.Load() != before {
			t.Fatal("reused file fetched from server")
		}
	})

	t.Run("hash mismatch rejected and temp removed", func(t *testing.T) {
		dir := t.TempDir()
		dest := filepath.Join(dir, "base.apk")
		f := File{Name: "base.apk", URL: server.URL + "/wrong", Size: int64(len(wrong)), SHA1: hex.EncodeToString(sha1sum[:])}
		if _, err := c.downloadOne(context.Background(), device, &Delivery{}, f, dest); err == nil {
			t.Fatal("expected hash mismatch")
		}
		if _, err := os.Stat(dest); !os.IsNotExist(err) {
			t.Fatalf("dest exists after mismatch: %v", err)
		}
		entries, _ := os.ReadDir(dir)
		if len(entries) != 0 {
			t.Fatalf("temp files left after mismatch: %v", entries)
		}
	})

	t.Run("zero-byte hashless accepted and reused", func(t *testing.T) {
		dir := t.TempDir()
		dest := filepath.Join(dir, "empty.bin")
		f := File{Name: "empty.bin", URL: server.URL + "/empty", Size: 0}
		reused, err := c.downloadOne(context.Background(), device, &Delivery{}, f, dest)
		if err != nil || reused {
			t.Fatalf("downloadOne = reused %v, err %v", reused, err)
		}
		st, err := os.Stat(dest)
		if err != nil || st.Size() != 0 {
			t.Fatalf("zero-byte file stat = %v, %v", st, err)
		}
		reused, err = c.downloadOne(context.Background(), device, &Delivery{}, f, dest)
		if err != nil || !reused {
			t.Fatalf("reuse = %v, %v", reused, err)
		}
	})

	t.Run("concurrent downloads use unique temp files", func(t *testing.T) {
		dir := t.TempDir()
		dest := filepath.Join(dir, "base.apk")
		var wg sync.WaitGroup
		var arrived sync.WaitGroup
		arrived.Add(2)
		barrierServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			arrived.Done()
			arrived.Wait()
			_, _ = w.Write(content)
		}))
		defer barrierServer.Close()
		cc := &Client{downloadHTTP: barrierServer.Client()}
		f := File{Name: "base.apk", URL: barrierServer.URL + "/base", Size: int64(len(content)), SHA256: hex.EncodeToString(sha256sum[:])}
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		errs := make(chan error, 2)
		for i := 0; i < 2; i++ {
			wg.Add(1)
			go func() {
				defer wg.Done()
				_, err := cc.downloadOne(ctx, device, &Delivery{}, f, dest)
				errs <- err
			}()
		}
		wg.Wait()
		close(errs)
		for err := range errs {
			if err != nil {
				t.Fatalf("concurrent download error: %v", err)
			}
		}
		data, err := os.ReadFile(dest)
		if err != nil || !bytes.Equal(data, content) {
			t.Fatalf("content = %q, %v", data, err)
		}
		entries, _ := os.ReadDir(dir)
		if len(entries) != 1 || entries[0].Name() != "base.apk" {
			t.Fatalf("unexpected files after concurrent download: %v", entries)
		}
	})
}
