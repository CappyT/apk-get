// SPDX-License-Identifier: GPL-3.0-or-later

package play

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"strings"

	pbv1 "github.com/CappyT/apk-get/internal/play/pb/v1"
	pbv2 "github.com/CappyT/apk-get/internal/play/pb/v2"
	"google.golang.org/protobuf/proto"
)

// File is one downloadable artifact of a delivery: base APK, split APK or OBB.
type File struct {
	Name   string `json:"name"`
	Type   string `json:"type"`
	URL    string `json:"-"`
	Size   int64  `json:"size"`
	SHA1   string `json:"sha1,omitempty"`
	SHA256 string `json:"sha256,omitempty"`
	MD5    string `json:"md5,omitempty"`
	Split  string `json:"split,omitempty"`
}

// Delivery is Play's response for one package version and device.
type Delivery struct {
	PackageName       string            `json:"packageName"`
	VersionCode       int64             `json:"versionCode"`
	ServedVersionCode int64             `json:"servedVersionCode,omitempty"`
	Cookies           map[string]string `json:"-"`
	Files             []File            `json:"files"`
}

func decodeHashB64(s string) (string, error) {
	if s == "" {
		return "", nil
	}
	for _, enc := range []*base64.Encoding{base64.RawURLEncoding, base64.URLEncoding, base64.RawStdEncoding, base64.StdEncoding} {
		if b, err := enc.DecodeString(s); err == nil {
			return hex.EncodeToString(b), nil
		}
	}
	return "", fmt.Errorf("invalid base64 hash %q", s)
}

func deliveryHash(s string, size int) (string, error) {
	h, err := decodeHashB64(s)
	if err != nil {
		return "", &PlayError{Code: -1, Kind: "malformed response", Reason: "cannot decode delivery hash: " + err.Error()}
	}
	if h != "" && len(h) != size*2 {
		return "", &PlayError{Code: -1, Kind: "malformed response", Reason: fmt.Sprintf("delivery hash has %d bytes, want %d", len(h)/2, size)}
	}
	return h, nil
}

// ResolveDelivery asks Play for the base APK, splits and OBBs matching device.
// packageName/versionCode/offerType normally come from App details.
func (c *Client) ResolveDelivery(ctx context.Context, device DeviceProfile, packageName string, versionCode int64, offerType int, certificateHash, splitModule string) (*Delivery, error) {
	s, err := c.sessionFor(ctx, device)
	if err != nil {
		return nil, err
	}
	resolve := func(s *Session) (*Delivery, error) {
		if s.Authenticated {
			return c.resolveDeliveryAuthenticated(ctx, s, packageName, versionCode, offerType, certificateHash, splitModule)
		}
		return c.resolveDeliveryAnonymous(ctx, s, packageName, versionCode, offerType, certificateHash, splitModule)
	}
	d, err := resolve(s)
	if isAuthPlayError(err) {
		c.invalidateSession(s)
		fresh, mintErr := c.sessionFor(ctx, device)
		if mintErr != nil {
			return nil, mintErr
		}
		d, err = resolve(fresh)
	}
	if err != nil {
		return nil, err
	}
	if len(d.Files) == 0 {
		return nil, &PlayError{Code: -1, Kind: "no files", Reason: "Play returned no files for " + packageName}
	}
	return d, nil
}

func deliveryStatusError(status int) error {
	switch status {
	case 2:
		return &PlayError{Code: status, Kind: "not supported", Reason: "app not supported (geo-restricted or incompatible) (2)"}
	case 3:
		return &PlayError{Code: status, Kind: "not purchased", Reason: "app not purchased (3)"}
	case 7:
		return &PlayError{Code: status, Kind: "removed", Reason: "app removed (7)"}
	case 9:
		return &PlayError{Code: status, Kind: "not supported", Reason: "app not supported (9)"}
	default:
		return &PlayError{Code: status, Kind: "unknown", Reason: fmt.Sprintf("delivery status %d", status)}
	}
}

func deliveryQuery(packageName string, versionCode int64, offerType int, certificateHash, splitModule string) url.Values {
	q := url.Values{}
	q.Set("doc", packageName)
	q.Set("vc", strconv.FormatInt(versionCode, 10))
	q.Set("ot", strconv.Itoa(offerType))
	if certificateHash != "" {
		q.Set("ch", certificateHash)
	}
	if splitModule != "" {
		q.Set("mn", splitModule)
	}
	return q
}

func (c *Client) resolveDeliveryAnonymous(ctx context.Context, s *Session, packageName string, versionCode int64, offerType int, certificateHash, splitModule string) (*Delivery, error) {
	headers, err := anonymousHeaders(s, "")
	if err != nil {
		return nil, err
	}
	q := deliveryQuery(packageName, versionCode, offerType, certificateHash, splitModule)
	body, _, err := c.do(ctx, http.MethodGet, deliveryURLAnonymous, q, headers, nil, "", "")
	if err != nil {
		return nil, err
	}
	var resp pbv2.PlayResponse
	if err := proto.Unmarshal(body, &resp); err != nil {
		return nil, &PlayError{Code: -1, Kind: "malformed response", Reason: "cannot parse delivery response: " + err.Error()}
	}
	dr := resp.GetPayload().GetDeliveryResponse()
	if dr == nil {
		return nil, &PlayError{Code: -1, Kind: "malformed response", Reason: "delivery response has no payload"}
	}
	if dr.GetStatus() != 1 {
		return nil, deliveryStatusError(int(dr.GetStatus()))
	}
	return mapDeliveryV2(packageName, versionCode, dr.GetAppDelivery())
}

func mapDeliveryV2(packageName string, versionCode int64, data *pbv2.AppDelivery) (*Delivery, error) {
	servedVersion := int64(data.GetServedVersionCode())
	d := &Delivery{
		PackageName:       packageName,
		VersionCode:       servedVersion,
		ServedVersionCode: servedVersion,
		Cookies:           map[string]string{},
	}
	for _, ck := range data.GetCookies() {
		d.Cookies[ck.GetName()] = ck.GetValue()
	}
	if data.GetDownloadUrl() != "" || data.GetFilePatch() != nil {
		sha1, err := deliveryHash(data.GetSha1(), 20)
		if err != nil {
			return nil, err
		}
		sha256, err := deliveryHash(data.GetSha256Hash(), 32)
		if err != nil {
			return nil, err
		}
		md5, err := deliveryHash(data.GetMd5(), 16)
		if err != nil {
			return nil, err
		}
		d.Files = append(d.Files, File{
			Name:   "base.apk",
			Type:   "base",
			URL:    data.GetDownloadUrl(),
			Size:   data.GetDownloadSize(),
			SHA1:   sha1,
			SHA256: sha256,
			MD5:    md5,
		})
	}
	for _, extra := range data.GetExtraFiles() {
		obbVersion := extra.GetVersionCode()
		if obbVersion == 0 {
			obbVersion = versionCode
		}
		prefix, typ := "main", "obb"
		if extra.GetFileType() != 0 {
			prefix, typ = "patch", "patch-obb"
		}
		sha1, err := deliveryHash(extra.GetSha1(), 20)
		if err != nil {
			return nil, err
		}
		d.Files = append(d.Files, File{
			Name: fmt.Sprintf("%s.%d.%s.obb", prefix, obbVersion, packageName),
			Type: typ,
			URL:  extra.GetDownloadUrl(),
			Size: extra.GetSize(),
			SHA1: sha1,
		})
	}
	for _, split := range data.GetSplitDelivery() {
		sha1, err := deliveryHash(split.GetSha1(), 20)
		if err != nil {
			return nil, err
		}
		sha256, err := deliveryHash(split.GetSha256(), 32)
		if err != nil {
			return nil, err
		}
		md5, err := deliveryHash(split.GetMd5(), 16)
		if err != nil {
			return nil, err
		}
		d.Files = append(d.Files, File{
			Name:   split.GetName() + ".apk",
			Type:   "split",
			Split:  split.GetName(),
			URL:    split.GetDownloadUrl(),
			Size:   split.GetDownloadSize(),
			SHA1:   sha1,
			SHA256: sha256,
			MD5:    md5,
		})
	}
	return d, nil
}

func mapDeliveryV1(packageName string, versionCode int64, data *pbv1.AndroidAppDeliveryData) (*Delivery, error) {
	servedVersion := int64(data.GetServedVersionCode())
	d := &Delivery{
		PackageName:       packageName,
		VersionCode:       servedVersion,
		ServedVersionCode: servedVersion,
		Cookies:           map[string]string{},
	}
	for _, ck := range data.GetDownloadAuthCookie() {
		d.Cookies[ck.GetName()] = ck.GetValue()
	}
	if data.GetDownloadUrl() != "" || data.GetPatchData() != nil {
		sha1, err := deliveryHash(data.GetSha1(), 20)
		if err != nil {
			return nil, err
		}
		sha256, err := deliveryHash(data.GetSha256(), 32)
		if err != nil {
			return nil, err
		}
		md5, err := deliveryHash(data.GetMd5(), 16)
		if err != nil {
			return nil, err
		}
		d.Files = append(d.Files, File{
			Name:   "base.apk",
			Type:   "base",
			URL:    data.GetDownloadUrl(),
			Size:   data.GetDownloadSize(),
			SHA1:   sha1,
			SHA256: sha256,
			MD5:    md5,
		})
	}
	for _, extra := range data.GetAdditionalFile() {
		obbVersion := int64(extra.GetVersionCode())
		if obbVersion == 0 {
			obbVersion = versionCode
		}
		prefix, typ := "main", "obb"
		if extra.GetFileType() != 0 {
			prefix, typ = "patch", "patch-obb"
		}
		sha1, err := deliveryHash(extra.GetSha1(), 20)
		if err != nil {
			return nil, err
		}
		d.Files = append(d.Files, File{
			Name: fmt.Sprintf("%s.%d.%s.obb", prefix, obbVersion, packageName),
			Type: typ,
			URL:  extra.GetDownloadUrl(),
			Size: extra.GetSize(),
			SHA1: sha1,
		})
	}
	for _, split := range data.GetSplitDeliveryData() {
		sha1, err := deliveryHash(split.GetSha1(), 20)
		if err != nil {
			return nil, err
		}
		sha256, err := deliveryHash(split.GetSha256(), 32)
		if err != nil {
			return nil, err
		}
		md5, err := deliveryHash(split.GetMd5(), 16)
		if err != nil {
			return nil, err
		}
		d.Files = append(d.Files, File{
			Name:   split.GetName() + ".apk",
			Type:   "split",
			Split:  split.GetName(),
			URL:    split.GetDownloadUrl(),
			Size:   split.GetDownloadSize(),
			SHA1:   sha1,
			SHA256: sha256,
			MD5:    md5,
		})
	}
	return d, nil
}

func (c *Client) resolveDeliveryAuthenticated(ctx context.Context, s *Session, packageName string, versionCode int64, offerType int, certificateHash, splitModule string) (*Delivery, error) {
	// /acquire registers a free app on the account. Failures do not stop delivery.
	c.acquireAuthenticated(ctx, s, packageName, versionCode, offerType)

	deliveryToken, err := c.purchaseAuthenticated(ctx, s, packageName, versionCode, offerType, certificateHash)
	if err != nil {
		return nil, err
	}
	q := deliveryQuery(packageName, versionCode, offerType, certificateHash, splitModule)
	if deliveryToken != "" {
		q.Set("dtok", deliveryToken)
	}
	body, _, err := c.do(ctx, http.MethodGet, deliveryURLAuth, q, dfeHeaders(s), nil, "", "")
	if err != nil {
		return nil, err
	}
	var resp pbv1.ResponseWrapper
	if err := proto.Unmarshal(body, &resp); err != nil {
		return nil, &PlayError{Code: -1, Kind: "malformed response", Reason: "cannot parse delivery response: " + err.Error()}
	}
	dr := resp.GetPayload().GetDeliveryResponse()
	if dr == nil {
		return nil, &PlayError{Code: -1, Kind: "malformed response", Reason: "delivery response has no payload"}
	}
	if dr.GetStatus() != 1 {
		return nil, deliveryStatusError(int(dr.GetStatus()))
	}
	return mapDeliveryV1(packageName, versionCode, dr.GetAppDeliveryData())
}

func randomNonce() string {
	b := make([]byte, 256)
	_, _ = rand.Read(b)
	return "nonce=" + base64.RawURLEncoding.EncodeToString(b)
}

func (c *Client) acquireAuthenticated(ctx context.Context, s *Session, packageName string, versionCode int64, offerType int) {
	req := &pbv1.AcquireRequest{
		Package: &pbv1.AcquireRequest_Package{
			Payload: &pbv1.AcquireRequest_Package_Payload{
				PackageName: proto.String(packageName),
				F2:          proto.Uint32(1),
				F3:          proto.Uint32(3),
			},
			F2: proto.Uint32(1),
		},
		Version: &pbv1.AcquireRequest_Version{
			VersionCode: proto.Uint64(uint64(versionCode)),
			F3:          proto.Uint32(0),
		},
		OfferType: proto.Uint32(uint32(offerType)),
		F15:       proto.Uint32(0),
		Nonce:     proto.String(randomNonce()),
		F25:       proto.Uint32(2),
		M30: &pbv1.AcquireRequest_Message30{
			F1: proto.Uint32(2),
			F2: proto.Uint32(0),
		},
	}
	body, err := proto.Marshal(req)
	if err != nil {
		return
	}
	_, _, _ = c.do(ctx, http.MethodPost, acquireURLAuth, nil, dfeHeaders(s), body, "application/x-protobuf", "")
}

func (c *Client) purchaseAuthenticated(ctx context.Context, s *Session, packageName string, versionCode int64, offerType int, certificateHash string) (string, error) {
	q := deliveryQuery(packageName, versionCode, offerType, certificateHash, "")
	body, _, err := c.do(ctx, http.MethodPost, purchaseURLAuth, q, dfeHeaders(s), nil, "", "")
	if err != nil {
		// /purchase answers 400 for paid apps; /delivery still serves owned apps.
		var pe *PlayError
		if errors.As(err, &pe) && pe.Code == http.StatusBadRequest {
			return "", nil
		}
		return "", err
	}
	var resp pbv1.ResponseWrapper
	if err := proto.Unmarshal(body, &resp); err != nil {
		return "", &PlayError{Code: -1, Kind: "malformed response", Reason: "cannot parse purchase response: " + err.Error()}
	}
	return resp.GetPayload().GetBuyResponse().GetEncodedDeliveryToken(), nil
}

// normalizeCertHash trims a certificate hash and passes it through unchanged:
// Play expects the URL-safe unpadded base64 SHA-1 shown in App.Certificates.
func normalizeCertHash(s string) string {
	return strings.TrimSpace(s)
}
