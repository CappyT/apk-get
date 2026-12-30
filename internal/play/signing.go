// SPDX-License-Identifier: GPL-3.0-or-later

package play

import (
	"bytes"
	"compress/gzip"
	"crypto/rand"
	"encoding/base64"
	"encoding/binary"
	"fmt"
	"strconv"
	"strings"
	"time"

	pbv2 "github.com/CappyT/apk-get/internal/play/pb/v2"
	"google.golang.org/protobuf/proto"
)

func gzipData(data []byte) ([]byte, error) {
	var buf bytes.Buffer
	zw := gzip.NewWriter(&buf)
	if _, err := zw.Write(data); err != nil {
		return nil, err
	}
	if err := zw.Close(); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

// gzipBase64URL matches gplayapi's GzipBase64.encodeGzipped: gzip then
// URL-safe base64, unpadded by default.
func gzipBase64URL(data []byte, padded bool) (string, error) {
	gz, err := gzipData(data)
	if err != nil {
		return "", err
	}
	if padded {
		return base64.URLEncoding.EncodeToString(gz), nil
	}
	return base64.RawURLEncoding.EncodeToString(gz), nil
}

func marshalGzipBase64(m proto.Message) (string, error) {
	raw, err := proto.Marshal(m)
	if err != nil {
		return "", err
	}
	return gzipBase64URL(raw, false)
}

func newUUID() string {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		panic(err)
	}
	b[6] = (b[6] & 0x0f) | 0x40
	b[8] = (b[8] & 0x3f) | 0x80
	return fmt.Sprintf("%08x-%04x-%04x-%04x-%012x",
		binary.BigEndian.Uint32(b[0:4]),
		binary.BigEndian.Uint16(b[4:6]),
		binary.BigEndian.Uint16(b[6:8]),
		binary.BigEndian.Uint16(b[8:10]),
		b[10:16])
}

func userAgentPlay(d DeviceProfile) string {
	return "Android-Finsky/" + d.Property("Vending.versionString") +
		" (api=3,versionCode=" + d.Property("Vending.version") +
		",sdk=" + d.Property("Build.VERSION.SDK_INT") +
		",device=" + d.Property("Build.DEVICE") +
		",hardware=" + d.Property("Build.HARDWARE") +
		",product=" + d.Property("Build.PRODUCT") +
		",platformVersionRelease=" + d.Property("Build.VERSION.RELEASE") +
		",model=" + d.Property("Build.MODEL") +
		",buildId=" + d.Property("Build.ID") +
		",isWideScreen=0,supportedAbis=" + strings.Join(d.Platforms, ";") + ")"
}

func userAgentAuth(d DeviceProfile) string {
	return "GoogleAuth/1.4 (" + d.Property("Build.DEVICE") + " " + d.Property("Build.ID") + ")"
}

// userAgentDalvik is the User-Agent every anonymous request sends.
func userAgentDalvik(d DeviceProfile) string {
	return "Dalvik/2.1.0 (Linux; U; Android " + d.Property("Build.VERSION.SDK_INT") +
		"; " + d.Property("Build.BRAND") + " " + d.Property("Build.MODEL") +
		" Build/" + d.Property("Build.ID") + ")"
}

func parseGsfID(gsfID string) uint64 {
	v, _ := strconv.ParseUint(gsfID, 16, 64)
	return v
}

// psRhHeader builds the X-PS-RH header for the anonymous lane.
func psRhHeader(s *Session) (string, error) {
	if s.GsfID == "" {
		return "", fmt.Errorf("X-PS-RH requires a non-blank gsfId")
	}
	now := time.Now()
	ts := &pbv2.Timestamp{
		Seconds: uint64(now.UnixMilli() / 1000),
		Nanos:   uint32((now.UnixMilli() % 1000) * 1_000_000),
	}

	tsContainer := &pbv2.TimestampContainer{
		NestedTimestamp: &pbv2.NestedTimestamp{
			Wrapper:   &pbv2.TimestampWrapper{Timestamp: ts},
			Timestamp: ts,
		},
	}
	encodedTS, err := marshalGzipBase64(tsContainer)
	if err != nil {
		return "", err
	}

	entry := &pbv2.TimestampEntry{Entry: s.Locale.Country, Timestamp: ts}
	locality := &pbv2.Locality{
		Unknown1:    proto.Uint32(1),
		Unknown2:    proto.Uint32(2),
		CountryCode: proto.String(""),
		Region:      entry,
		Country:     entry,
		Unknown3:    proto.Uint32(0),
	}
	encodedLocality, err := marshalGzipBase64(locality)
	if err != nil {
		return "", err
	}

	props := s.Device.Props
	sdk := uint32(s.Device.Int("Build.VERSION.SDK_INT"))
	if sdk == 0 {
		sdk = 34
	}
	// gplayapi reads "Vending.versionCode" (not "Vending.version"); the bundled
	// profiles do not carry it, so this falls back to the library default.
	vendingCode := uint64(s.Device.Int64("Vending.versionCode"))
	if vendingCode == 0 {
		vendingCode = 82201710
	}

	header := &pbv2.RequestHeader{
		EncodedTimestamps: &pbv2.StringWrapper{Data: encodedTS},
		Locality:          &pbv2.LocalityWrapper{EncodedLocalityProto: proto.String(encodedLocality)},
		Unknown:           &pbv2.IntWrapper{Integer: proto.Uint32(5)},
		Empty:             proto.String(""),
		DeviceMeta: &pbv2.DeviceMeta{
			Android: &pbv2.AndroidVersionMeta{
				AndroidSdk:     proto.Uint32(sdk),
				BuildNumber:    proto.String(props["Build.ID"]),
				AndroidVersion: proto.String(props["Build.VERSION.RELEASE"]),
				Unknown:        proto.Uint64(vendingCode),
			},
			Unknown1: &pbv2.UnknownByte12{},
			Unknown2: proto.Uint32(1),
		},
		UserAgent: &pbv2.UserAgent{
			DeviceName:        proto.String(props["Build.DEVICE"]),
			DeviceHardware:    proto.String(props["Build.HARDWARE"]),
			DeviceModelName:   proto.String(props["Build.MODEL"]),
			FinskyVersion:     proto.String("Finsky/" + props["Vending.versionString"]),
			DeviceProductName: proto.String(props["Build.PRODUCT"]),
			AndroidId:         proto.Uint64(parseGsfID(s.GsfID)),
			BuildFingerprint:  proto.String(props["Build.FINGERPRINT"]),
		},
		Uuid: &pbv2.Uuid{Uuid: proto.String(newUUID()), Unknown: proto.Uint32(2)},
	}

	return marshalGzipBase64(header)
}

// anonymousHeaders are the headers for anonymous /fdfe/getItems and
// /fdfe/delivery calls. fieldMask is only set for getItems.
func anonymousHeaders(s *Session, fieldMask string) (map[string]string, error) {
	psrh, err := psRhHeader(s)
	if err != nil {
		return nil, err
	}
	locales := append([]Locale{s.Locale}, s.AdditionalLocales...)
	langs := make([]string, 0, len(locales))
	for _, l := range locales {
		langs = append(langs, l.BCP47())
	}
	h := map[string]string{
		"User-Agent":          userAgentDalvik(s.Device),
		"accept-language":     s.Locale.BCP47(),
		"x-dfe-userlanguages": strings.Join(langs, ","),
		"x-ps-rh":             psrh,
	}
	if fieldMask != "" {
		h["x-dfe-item-field-mask"] = fieldMask
	}
	return h, nil
}

// dfeHeaders are the signed headers for authenticated /fdfe calls, uploadDeviceConfig
// and /auth. The auth token may be blank during session bootstrap.
func dfeHeaders(s *Session) map[string]string {
	locales := append([]Locale{s.Locale}, s.AdditionalLocales...)
	langs := make([]string, 0, len(locales))
	for _, l := range locales {
		langs = append(langs, l.UserLanguagesString())
	}
	h := map[string]string{
		"Authorization":               "Bearer " + s.AuthToken,
		"User-Agent":                  userAgentPlay(s.Device),
		"X-DFE-Device-Id":             s.GsfID,
		"Accept-Language":             s.Locale.BCP47(),
		"X-DFE-Encoded-Targets":       encodedTargets,
		"X-DFE-Phenotype":             phenotype,
		"X-DFE-Client-Id":             "am-android-google",
		"X-DFE-Network-Type":          "4",
		"X-DFE-Content-Filters":       "",
		"X-Limit-Ad-Tracking-Enabled": "false",
		"X-Ad-Id":                     "",
		"X-DFE-UserLanguages":         strings.Join(langs, ","),
		"X-DFE-Request-Params":        "timeoutMs=4000",
	}
	if s.CheckinConsistencyToken != "" {
		h["X-DFE-Device-Checkin-Consistency-Token"] = s.CheckinConsistencyToken
	}
	if s.DeviceConfigToken != "" {
		h["X-DFE-Device-Config-Token"] = s.DeviceConfigToken
	}
	if s.dfeCookie != "" {
		h["X-DFE-Cookie"] = s.dfeCookie
	}
	if mcc := s.Device.Property("SimOperator"); mcc != "" {
		h["X-DFE-MCCMNC"] = mcc
	}
	return h
}

func authHeaders(d DeviceProfile, gsfID string) map[string]string {
	h := map[string]string{
		"app":        "com.google.android.gms",
		"User-Agent": userAgentAuth(d),
	}
	if gsfID != "" {
		h["device"] = gsfID
	}
	return h
}

func bitSetBytes(fields []int) []byte {
	maxBit := 0
	for _, f := range fields {
		if f > maxBit {
			maxBit = f
		}
	}
	if maxBit == 0 {
		return nil
	}
	b := make([]byte, maxBit/8+1)
	for _, f := range fields {
		b[f/8] |= 1 << (uint(f) % 8)
	}
	for len(b) > 0 && b[len(b)-1] == 0 {
		b = b[:len(b)-1]
	}
	return b
}

var (
	regionalFieldsAll = []int{1, 2, 6, 7, 8, 9, 10, 11, 12, 14, 15, 17, 18, 19, 21, 25, 26, 27, 28, 29, 30, 31, 32, 33, 34, 38, 40, 41}
	genericFieldsAll  = []int{1, 2, 3, 4, 8, 9, 10, 11, 12, 13, 14, 15, 16, 20, 22, 23, 24, 25, 26, 27, 28, 29, 30, 31, 32, 34, 36, 37, 40, 41, 42, 43, 44, 45, 47, 48, 55, 56, 58, 59, 60, 61, 62, 63, 64, 66, 67, 68, 70, 72, 73, 75, 76, 77, 79, 81, 82, 83, 84, 86, 88, 90, 91, 92, 95, 97, 100, 103, 105, 111, 112, 116}
)

// encodeItemFieldMask builds the x-dfe-item-field-mask header: raw protobuf
// then standard base64 without padding.
func encodeItemFieldMask(regional, generic []int) (string, error) {
	mask := &pbv2.FieldMask{}
	if shared := bitSetBytes(regional); len(shared) > 0 {
		mask.SharedFields = shared
	}
	if typeSpecific := bitSetBytes(generic); len(typeSpecific) > 0 {
		mask.TypeSpecificFields = typeSpecific
	}
	raw, err := proto.Marshal(mask)
	if err != nil {
		return "", err
	}
	return base64.RawStdEncoding.EncodeToString(raw), nil
}
