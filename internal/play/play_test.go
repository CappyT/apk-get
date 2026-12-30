// SPDX-License-Identifier: GPL-3.0-or-later

package play

import (
	"bytes"
	"compress/gzip"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"io"
	"math"
	"testing"

	pbv1 "github.com/CappyT/apk-get/internal/play/pb/v1"
	pbv2 "github.com/CappyT/apk-get/internal/play/pb/v2"
	"google.golang.org/protobuf/proto"
)

func TestDevicesLoad(t *testing.T) {
	devices := LoadDevices()
	if len(devices) < 20 {
		t.Fatalf("expected bundled devices, got %d", len(devices))
	}
	px, ok := DeviceByID("px_9a")
	if !ok {
		t.Fatal("px_9a missing")
	}
	if px.Name != "Google Pixel 9a" || px.SDK != 35 {
		t.Fatalf("unexpected px_9a: %+v", px)
	}
	if got := px.Property("Build.FINGERPRINT"); got != "google/tegu/tegu:15/BD4A.250405.003/13238919:user/release-keys" {
		t.Fatalf("properties unescape failed: %q", got)
	}
	if len(px.Platforms) != 1 || px.Platforms[0] != "arm64-v8a" {
		t.Fatalf("unexpected px_9a platforms: %v", px.Platforms)
	}
}

func TestDeviceForArch(t *testing.T) {
	cases := map[string]string{
		"arm64-v8a":   "arm64-v8a",
		"arm64":       "arm64-v8a",
		"armeabi-v7a": "armeabi-v7a",
		"arm":         "armeabi-v7a",
		"x86_64":      "x86_64",
		"x86":         "x86",
	}
	for in, wantPlatform := range cases {
		d, err := DeviceForArch(in)
		if err != nil {
			t.Fatalf("DeviceForArch(%q): %v", in, err)
		}
		if len(d.Platforms) == 0 || d.Platforms[0] != wantPlatform {
			t.Fatalf("DeviceForArch(%q) primary platform = %v, want %s", in, d.Platforms, wantPlatform)
		}
	}
	if _, err := DeviceForArch("mips"); err == nil {
		t.Fatal("expected error for unsupported architecture")
	}
}

func TestResolveDeviceConflict(t *testing.T) {
	if _, err := ResolveDevice("px_9a", "x86"); err == nil {
		t.Fatal("expected mismatch error for px_9a + x86")
	}
	d, err := ResolveDevice("rm_5_pro", "armeabi-v7a")
	if err != nil || d.ID != "rm_5_pro" {
		t.Fatalf("matching device + arch failed: %v %v", d, err)
	}
	d, err = ResolveDevice("", "")
	if err != nil || d.ID != "px_9a" {
		t.Fatalf("default device = %v, %v", d, err)
	}
}

func TestFieldMaskHeader(t *testing.T) {
	mask, err := encodeItemFieldMask(regionalFieldsAll, genericFieldsAll)
	if err != nil {
		t.Fatal(err)
	}
	const want = "GgbG3y7+RwMiDx7/0f81v4H9XbtenZKCEQ"
	if mask != want {
		t.Fatalf("field mask = %q, want %q", mask, want)
	}
}

func mustGunzip(t *testing.T, s string) []byte {
	t.Helper()
	raw, err := base64.RawURLEncoding.DecodeString(s)
	if err != nil {
		t.Fatalf("base64 decode: %v", err)
	}
	zr, err := gzip.NewReader(bytes.NewReader(raw))
	if err != nil {
		t.Fatalf("gzip reader: %v", err)
	}
	defer zr.Close()
	out, err := io.ReadAll(zr)
	if err != nil {
		t.Fatalf("gunzip: %v", err)
	}
	return out
}

func TestPsRhHeaderStructure(t *testing.T) {
	d := DefaultDevice()
	s := &Session{Device: d, Locale: Locale{Language: "en", Country: "US"}, GsfID: "ffffffffffffffff"}
	headers, err := anonymousHeaders(s, "mask")
	if err != nil {
		t.Fatal(err)
	}
	if headers["x-dfe-item-field-mask"] != "mask" {
		t.Fatalf("field mask header missing: %v", headers)
	}
	if headers["accept-language"] != "en-US" {
		t.Fatalf("accept-language = %q", headers["accept-language"])
	}
	if len(headers["User-Agent"]) < 15 || headers["User-Agent"][:15] != "Dalvik/2.1.0 (L" {
		t.Fatalf("unexpected User-Agent: %q", headers["User-Agent"])
	}

	var hdr pbv2.RequestHeader
	if err := proto.Unmarshal(mustGunzip(t, headers["x-ps-rh"]), &hdr); err != nil {
		t.Fatalf("parse RequestHeader: %v", err)
	}
	if hdr.GetUserAgent().GetDeviceName() != d.Property("Build.DEVICE") {
		t.Fatalf("deviceName = %q", hdr.GetUserAgent().GetDeviceName())
	}
	if hdr.GetUserAgent().GetDeviceModelName() != d.Property("Build.MODEL") {
		t.Fatalf("deviceModel = %q", hdr.GetUserAgent().GetDeviceModelName())
	}
	if hdr.GetUserAgent().GetBuildFingerprint() != d.Property("Build.FINGERPRINT") {
		t.Fatalf("fingerprint = %q", hdr.GetUserAgent().GetBuildFingerprint())
	}
	if hdr.GetUserAgent().GetAndroidId() != math.MaxUint64 {
		t.Fatalf("overflowing gsfId lost: %x", hdr.GetUserAgent().GetAndroidId())
	}
	if hdr.GetDeviceMeta().GetAndroid().GetAndroidSdk() != 35 {
		t.Fatalf("sdk = %d", hdr.GetDeviceMeta().GetAndroid().GetAndroidSdk())
	}
	if hdr.GetDeviceMeta().GetAndroid().GetUnknown() != 82201710 {
		t.Fatalf("vending code = %d", hdr.GetDeviceMeta().GetAndroid().GetUnknown())
	}
	if hdr.Empty == nil || *hdr.Empty != "" {
		t.Fatal("empty presence field missing")
	}
	if hdr.GetUnknown().GetInteger() != 5 {
		t.Fatal("unknown field missing")
	}
	if hdr.GetDeviceMeta().GetUnknown1() == nil || hdr.GetDeviceMeta().GetUnknown2() != 1 {
		t.Fatal("deviceMeta presence fields missing")
	}
	if hdr.GetUuid().GetUnknown() != 2 || len(hdr.GetUuid().GetUuid()) != 36 {
		t.Fatalf("uuid = %q unknown=%d", hdr.GetUuid().GetUuid(), hdr.GetUuid().GetUnknown())
	}

	var tc pbv2.TimestampContainer
	if err := proto.Unmarshal(mustGunzip(t, hdr.GetEncodedTimestamps().GetData()), &tc); err != nil {
		t.Fatalf("parse timestamps: %v", err)
	}
	if tc.GetNestedTimestamp() == nil || tc.GetNestedTimestamp().GetWrapper() == nil ||
		tc.GetNestedTimestamp().GetTimestamp().GetSeconds() != tc.GetNestedTimestamp().GetWrapper().GetTimestamp().GetSeconds() {
		t.Fatal("nested timestamp shape wrong")
	}

	var loc pbv2.Locality
	if err := proto.Unmarshal(mustGunzip(t, hdr.GetLocality().GetEncodedLocalityProto()), &loc); err != nil {
		t.Fatalf("parse locality: %v", err)
	}
	if loc.GetRegion().GetEntry() != "US" || loc.GetCountry().GetEntry() != "US" {
		t.Fatalf("locality entries wrong: region=%q country=%q", loc.GetRegion().GetEntry(), loc.GetCountry().GetEntry())
	}
	if loc.GetUnknown1() != 1 || loc.GetUnknown2() != 2 || loc.GetUnknown3() != 0 {
		t.Fatalf("locality flags wrong: %d %d %d", loc.GetUnknown1(), loc.GetUnknown2(), loc.GetUnknown3())
	}
	if loc.CountryCode == nil || loc.GetCountryCode() != "" {
		t.Fatal("locality country code presence wrong")
	}
}

func TestCheckinBuilder(t *testing.T) {
	d := DefaultDevice()
	req := buildCheckinRequest(d, Locale{Language: "it", Country: "IT"})
	if req.GetLocale() != "it_IT" || req.GetVersion() != 3 || req.GetFragment() != 0 {
		t.Fatalf("checkin header fields wrong: locale=%q version=%d fragment=%d",
			req.GetLocale(), req.GetVersion(), req.GetFragment())
	}
	if req.GetDeviceConfiguration().GetNativePlatform()[0] != "arm64-v8a" {
		t.Fatalf("native platform = %v", req.GetDeviceConfiguration().GetNativePlatform())
	}
	build := req.GetCheckin().GetBuild()
	if build.GetId() != d.Property("Build.FINGERPRINT") || build.GetSdkVersion() != 35 {
		t.Fatalf("build proto wrong: %+v", build)
	}
	if build.GetGoogleServices() != 251333035 {
		t.Fatalf("google services = %d", build.GetGoogleServices())
	}
	if req.GetTimeZone() != d.Property("TimeZone") {
		t.Fatalf("timezone = %q", req.GetTimeZone())
	}
	x86, _ := DeviceForArch("x86")
	cfg := buildDeviceConfig(x86)
	if len(cfg.GetNativePlatform()) != 1 || cfg.GetNativePlatform()[0] != "x86" {
		t.Fatalf("x86 config platforms = %v", cfg.GetNativePlatform())
	}
	if cfg.GetLowRamDevice() != 0 || cfg.GetMaxNumOf_CPUCores() != 8 || cfg.GetTotalMemoryBytes() != 8589935000 {
		t.Fatalf("defaults wrong: lowRam=%d cores=%d mem=%d", cfg.GetLowRamDevice(), cfg.GetMaxNumOf_CPUCores(), cfg.GetTotalMemoryBytes())
	}
	if cfg.GetHasHardKeyboard() != (x86.Property("HasHardKeyboard") == "true") {
		t.Fatal("hard keyboard flag mismatch")
	}
}

func TestDeliveryMappingV2(t *testing.T) {
	sha1 := bytes.Repeat([]byte{0xab}, 20)
	sha256 := bytes.Repeat([]byte{0xcd}, 32)
	md5 := bytes.Repeat([]byte{0xef}, 16)
	ad := &pbv2.AppDelivery{
		DownloadSize: 100,
		Sha1:         base64.RawURLEncoding.EncodeToString(sha1),
		DownloadUrl:  "https://example.invalid/base",
		Sha256Hash:   base64.RawURLEncoding.EncodeToString(sha256),
		Md5:          base64.RawURLEncoding.EncodeToString(md5),
		Cookies:      []*pbv2.HttpCookie{{Name: "a", Value: "b"}},
		SplitDelivery: []*pbv2.SplitDelivery{{
			Name:         "config.arm64_v8a",
			DownloadSize: 50,
			Sha1:         base64.URLEncoding.EncodeToString(sha1),
			Sha256:       base64.RawURLEncoding.EncodeToString(sha256),
			DownloadUrl:  "https://example.invalid/split",
		}},
		ExtraFiles: []*pbv2.FileMetadata{{
			FileType:    0,
			VersionCode: 7,
			Size:        9,
			DownloadUrl: "https://example.invalid/obb",
			Sha1:        base64.RawURLEncoding.EncodeToString(sha1),
		}},
		ServedVersionCode: 42,
	}
	d, err := mapDeliveryV2("com.example", 42, ad)
	if err != nil {
		t.Fatal(err)
	}
	if d.VersionCode != 42 || d.ServedVersionCode != 42 || d.Cookies["a"] != "b" {
		t.Fatalf("delivery metadata wrong: %+v", d)
	}
	if len(d.Files) != 3 {
		t.Fatalf("expected 3 files, got %d", len(d.Files))
	}
	base := d.Files[0]
	if base.Name != "base.apk" || base.Type != "base" || base.Size != 100 || base.URL == "" {
		t.Fatalf("base file wrong: %+v", base)
	}
	if base.SHA1 != hex.EncodeToString(sha1) || base.SHA256 != hex.EncodeToString(sha256) || base.MD5 != hex.EncodeToString(md5) {
		t.Fatalf("base hashes wrong: %+v", base)
	}
	if d.Files[1].Type != "obb" || d.Files[1].Name != "main.7.com.example.obb" {
		t.Fatalf("obb wrong: %+v", d.Files[1])
	}
	split := d.Files[2]
	if split.Name != "config.arm64_v8a.apk" || split.Split != "config.arm64_v8a" || split.Type != "split" || split.Size != 50 {
		t.Fatalf("split wrong: %+v", split)
	}
	if split.SHA1 != hex.EncodeToString(sha1) || split.SHA256 != hex.EncodeToString(sha256) {
		t.Fatalf("split hashes wrong: %+v", split)
	}
}

func TestDeliveryMappingV1(t *testing.T) {
	sha1 := bytes.Repeat([]byte{0x11}, 20)
	ad := &pbv1.AndroidAppDeliveryData{
		DownloadSize: proto.Int64(10),
		Sha1:         proto.String(base64.RawURLEncoding.EncodeToString(sha1)),
		DownloadUrl:  proto.String("https://example.invalid/base"),
		SplitDeliveryData: []*pbv1.SplitDeliveryData{{
			Name:         proto.String("config.x86"),
			DownloadSize: proto.Int64(5),
			DownloadUrl:  proto.String("https://example.invalid/split"),
			Sha1:         proto.String(base64.RawURLEncoding.EncodeToString(sha1)),
		}},
		ServedVersionCode:  proto.Int32(3),
		DownloadAuthCookie: []*pbv1.HttpCookie{{Name: proto.String("k"), Value: proto.String("v")}},
	}
	d, err := mapDeliveryV1("com.example", 3, ad)
	if err != nil {
		t.Fatal(err)
	}
	if d.VersionCode != 3 || len(d.Files) != 2 || d.Files[0].Name != "base.apk" || d.Files[1].Name != "config.x86.apk" {
		t.Fatalf("v1 mapping wrong: %+v", d.Files)
	}
	if d.Files[1].SHA1 != hex.EncodeToString(sha1) || d.Cookies["k"] != "v" {
		t.Fatalf("v1 hashes/cookies wrong: %+v", d)
	}
	if err := deliveryStatusError(3); err == nil {
		t.Fatal("expected error for status 3")
	}
}

func TestDigSparseAndRPCFrames(t *testing.T) {
	sparse := []any{"Ludo King", map[string]any{"85": []any{"x"}}}
	if got := digString(sparse, 0); got != "Ludo King" {
		t.Fatalf("dig dense = %q", got)
	}
	if got := digString(sparse, 84, 0); got != "x" {
		t.Fatalf("dig sparse = %q", got)
	}

	inner, _ := json.Marshal([]any{"payload", map[string]any{"k": "v"}, nil})
	frame, _ := json.Marshal([]any{"wrb.fr", nil, string(inner), nil, nil, nil, "TestRPC@com.example"})
	body := ")]}'\n\n10\n" + "[" + string(frame) + "]\n"
	res, err := parseRPCFrames(body)
	if err != nil {
		t.Fatal(err)
	}
	if got := digString(res["TestRPC"]["com.example"], 1, "k"); got != "v" {
		t.Fatalf("parsed frame payload wrong: %v", res)
	}

	searchEntry, err := buildSearchRPC("fire fox")
	if err != nil {
		t.Fatal(err)
	}
	var arr []any
	if err := json.Unmarshal([]byte(searchEntry), &arr); err != nil {
		t.Fatalf("search rpc not JSON: %v", err)
	}
	if arr[0] != "lGYRle" || arr[3] != "SearchQueryBuilder@fire fox" {
		t.Fatalf("search rpc wrong: %v", arr)
	}
	var arg any
	if err := json.Unmarshal([]byte(arr[1].(string)), &arg); err != nil {
		t.Fatalf("search arg not JSON: %v", err)
	}
	if got := digString(arg, 0, 2, 0); got != "fire fox" {
		t.Fatalf("search arg query = %q", got)
	}

	metaEntry, err := buildMetadataRPC("com.example")
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal([]byte(metaEntry), &arr); err != nil {
		t.Fatalf("metadata rpc not JSON: %v", err)
	}
	if arr[0] != "Ws7gDc" || arr[3] != "MetadataBuilder@com.example" {
		t.Fatalf("metadata rpc wrong: %v", arr)
	}
	if err := json.Unmarshal([]byte(arr[1].(string)), &arg); err != nil {
		t.Fatalf("metadata arg not JSON: %v", err)
	}
	if got := digString(arg, 5, 0, 0); got != "com.example" {
		t.Fatalf("metadata arg package = %q", got)
	}
}

func TestNormalizeLocaleAndHashes(t *testing.T) {
	if l := ParseLocale("it_IT"); l.Bcp47ForTest() != "it-IT" {
		t.Fatalf("locale = %+v", l)
	}
	if l := ParseLocale("en"); l.Country != "US" {
		t.Fatalf("default country = %+v", l)
	}
	h := normalizeCertHash("  kg9Idqale0pqL0zK9l99Kc4m_yw  ")
	if h != "kg9Idqale0pqL0zK9l99Kc4m_yw" {
		t.Fatalf("cert hash normalization = %q", h)
	}
}

func (l Locale) Bcp47ForTest() string { return l.BCP47() }
