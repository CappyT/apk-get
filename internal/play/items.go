// SPDX-License-Identifier: GPL-3.0-or-later

package play

import (
	"context"
	"fmt"
	"net/http"

	pbv2 "github.com/CappyT/apk-get/internal/play/pb/v2"
	"google.golang.org/protobuf/proto"
)

type Rating struct {
	Average    float32 `json:"average"`
	Count      uint64  `json:"count,omitempty"`
	Label      string  `json:"label,omitempty"`
	CountLabel string  `json:"countLabel,omitempty"`
}

type ItemFile struct {
	Name        string `json:"name"`
	Type        string `json:"type"`
	Size        int64  `json:"size"`
	VersionCode int64  `json:"versionCode,omitempty"`
}

type Certificate struct {
	SHA1   string `json:"sha1,omitempty"`
	SHA256 string `json:"sha256,omitempty"`
}

// App is the Play metadata for one package.
type App struct {
	PackageName      string        `json:"packageName"`
	DisplayName      string        `json:"displayName"`
	DeveloperName    string        `json:"developerName,omitempty"`
	DeveloperEmail   string        `json:"developerEmail,omitempty"`
	DeveloperWebsite string        `json:"developerWebsite,omitempty"`
	Description      string        `json:"description,omitempty"`
	ShortDescription string        `json:"shortDescription,omitempty"`
	CategoryName     string        `json:"categoryName,omitempty"`
	VersionCode      int64         `json:"versionCode"`
	VersionName      string        `json:"versionName,omitempty"`
	OfferType        int           `json:"offerType"`
	Size             int64         `json:"size,omitempty"`
	IsFree           bool          `json:"isFree"`
	Price            string        `json:"price,omitempty"`
	InAppPurchases   string        `json:"inAppPurchases,omitempty"`
	Rating           Rating        `json:"rating"`
	Installs         int64         `json:"installs,omitempty"`
	InstallsExact    int64         `json:"installsExact,omitempty"`
	DownloadString   string        `json:"downloadString,omitempty"`
	IconURL          string        `json:"iconUrl,omitempty"`
	ContainsAds      bool          `json:"containsAds"`
	RestrictionCode  int           `json:"restrictionCode"`
	TargetSdk        int           `json:"targetSdk,omitempty"`
	UpdatedOn        string        `json:"updatedOn,omitempty"`
	ReleasedOn       string        `json:"releasedOn,omitempty"`
	PrivacyPolicyURL string        `json:"privacyPolicyUrl,omitempty"`
	ShareURL         string        `json:"shareUrl,omitempty"`
	Files            []ItemFile    `json:"files,omitempty"`
	Certificates     []Certificate `json:"certificates,omitempty"`
	Source           string        `json:"source,omitempty"`
}

func (c *Client) detailsForDevice(ctx context.Context, device DeviceProfile, packageNames []string) ([]App, *Session, error) {
	s, err := c.sessionFor(ctx, device)
	if err != nil {
		return nil, nil, err
	}
	apps, err := c.getItems(ctx, s, packageNames)
	if isAuthPlayError(err) {
		c.invalidateSession(s)
		fresh, mintErr := c.sessionFor(ctx, device)
		if mintErr != nil {
			return nil, nil, mintErr
		}
		apps, err = c.getItems(ctx, fresh, packageNames)
		s = fresh
	}
	return apps, s, err
}

// Details fetches /fdfe/getItems for one package, using the default device.
func (c *Client) Details(ctx context.Context, packageName string) (*App, error) {
	apps, err := c.DetailsForDevice(ctx, DefaultDevice(), []string{packageName})
	if err != nil {
		return nil, err
	}
	for i := range apps {
		if apps[i].PackageName == packageName {
			return &apps[i], nil
		}
	}
	return nil, &PlayError{Code: 404, Kind: "not found", Reason: "no app details for package " + packageName}
}

// DetailsForDevice fetches app details for a specific device profile.
func (c *Client) DetailsForDevice(ctx context.Context, device DeviceProfile, packageNames []string) ([]App, error) {
	apps, _, err := c.detailsForDevice(ctx, device, packageNames)
	return apps, err
}

func buildItemRequest(packageNames []string) *pbv2.ItemRequest {
	req := &pbv2.ItemRequest{}
	for _, pkg := range packageNames {
		req.Items = append(req.Items, &pbv2.ItemRequest_ItemWrapper{
			Info: &pbv2.ItemRequest_Info{
				Identifier: &pbv2.ItemRequest_Info_Identifier{Id: pkg},
			},
		})
	}
	return req
}

func (c *Client) getItems(ctx context.Context, s *Session, packageNames []string) ([]App, error) {
	if len(packageNames) == 0 {
		return nil, nil
	}
	mask, err := encodeItemFieldMask(regionalFieldsAll, genericFieldsAll)
	if err != nil {
		return nil, err
	}
	headers, err := anonymousHeaders(s, mask)
	if err != nil {
		return nil, err
	}
	if s.Authenticated && s.AuthToken != "" {
		headers["Authorization"] = "Bearer " + s.AuthToken
	}
	body, err := proto.Marshal(buildItemRequest(packageNames))
	if err != nil {
		return nil, err
	}
	respBody, _, err := c.do(ctx, http.MethodPost, getItemsURL, nil, headers, body, "application/x-protobuf", "")
	if err != nil {
		return nil, err
	}
	var resp pbv2.ItemResponse
	if err := proto.Unmarshal(respBody, &resp); err != nil {
		return nil, &PlayError{Code: -1, Kind: "malformed response", Reason: "cannot parse getItems response: " + err.Error()}
	}
	if s.Authenticated && len(resp.Item) > 0 {
		signedIn := false
		for _, it := range resp.Item {
			if it.GetMetadata().GetRegionalMetadata().GetSignedIn() != nil {
				signedIn = true
				break
			}
		}
		if !signedIn {
			return nil, &PlayError{Code: 401, Kind: "unauthorized", Reason: "Play did not accept the account token"}
		}
	}
	apps := make([]App, 0, len(resp.Item))
	for _, it := range resp.Item {
		if app := mapItem(it); app != nil {
			apps = append(apps, *app)
		}
	}
	return apps, nil
}

func mapItem(item *pbv2.ItemResponse_Item) *App {
	md := item.GetMetadata()
	pkg := md.GetPackageName().GetData()
	if pkg == "" {
		return nil
	}
	regional := md.GetRegionalMetadata()
	generic := md.GetGenericMetadata()
	vi := generic.GetVersionInfo()

	offerType := int(vi.GetOfferType())
	if offerType == 0 {
		offerType = 1
	}

	app := &App{
		PackageName:      pkg,
		DisplayName:      regional.GetAppName().GetData(),
		DeveloperName:    developerName(generic),
		DeveloperEmail:   generic.GetDeveloperInfo().GetEmail(),
		DeveloperWebsite: generic.GetDeveloperInfo().GetWebsite(),
		Description:      regional.GetDescription().GetData(),
		ShortDescription: generic.GetPromotionalDescription().GetData(),
		CategoryName:     regional.GetCategory().GetName(),
		VersionCode:      vi.GetVersionCode(),
		VersionName:      vi.GetVersionString(),
		OfferType:        offerType,
		Size:             generic.GetApkMetadataWrapper().GetTotalSize(),
		ContainsAds:      generic.GetContainsAds() != nil,
		RestrictionCode:  int(regional.GetAvailability().GetRestriction()),
		TargetSdk:        int(generic.GetDependencies().GetTargetSdk()),
		UpdatedOn:        generic.GetUpdateInfo().GetLastUpdated(),
		ReleasedOn:       generic.GetLaunchInfo().GetLaunchDate(),
		PrivacyPolicyURL: generic.GetPrivacyPolicy().GetTarget().GetPolicy().GetUrl(),
		ShareURL:         regional.GetShare().GetTarget().GetPlayStore().GetUrl(),
		InAppPurchases:   generic.GetInAppPurchases().GetPriceRange(),
		Installs:         generic.GetDownloads().GetCountRounded(),
		InstallsExact:    generic.GetDownloads().GetCountExact(),
		DownloadString:   generic.GetDownloads().GetLabelAbbreviated(),
		Rating: Rating{
			Average:    regional.GetRating().GetStarRating(),
			Count:      regional.GetRating().GetRatingCount(),
			Label:      regional.GetRating().GetRatingLabel(),
			CountLabel: regional.GetRating().GetRatingCountLabel(),
		},
		Source: "getItems",
	}

	if offers := regional.GetPrice().GetOfferWrapper().GetOffer(); len(offers) > 0 {
		offer := offers[0]
		app.IsFree = offer.GetAmount().GetMoney().GetMicros() == 0
		app.Price = offer.GetAmount().GetMoney().GetFormattedAmount()
	}
	if icons := regional.GetIcon().GetMetadata(); len(icons) > 0 {
		app.IconURL = icons[0].GetMetadata().GetUrl()
	}

	wrapper := generic.GetApkMetadataWrapper()
	meta := wrapper.GetMetadata()
	if base := meta.GetBaseApk(); base != nil {
		app.Files = append(app.Files, ItemFile{
			Name:        fmt.Sprintf("%s.%d.apk", pkg, vi.GetVersionCode()),
			Type:        "base",
			Size:        base.GetSize(),
			VersionCode: base.GetVersionCode(),
		})
	}
	for _, split := range meta.GetSplitApks() {
		app.Files = append(app.Files, ItemFile{
			Name:        fmt.Sprintf("%s.%d.apk", split.GetSplitName(), vi.GetVersionCode()),
			Type:        "split",
			Size:        split.GetInfo().GetSize(),
			VersionCode: split.GetInfo().GetVersionCode(),
		})
	}
	if mainObb := wrapper.GetMainObb(); mainObb != nil {
		obbVersion := mainObb.GetVersionCode()
		if obbVersion == 0 {
			obbVersion = vi.GetVersionCode()
		}
		app.Files = append(app.Files, ItemFile{
			Name:        fmt.Sprintf("main.%d.%s.obb", obbVersion, pkg),
			Type:        "obb",
			Size:        mainObb.GetSize(),
			VersionCode: mainObb.GetVersionCode(),
		})
	}
	if patchObb := wrapper.GetPatchObb(); patchObb != nil {
		obbVersion := patchObb.GetVersionCode()
		if obbVersion == 0 {
			obbVersion = vi.GetVersionCode()
		}
		app.Files = append(app.Files, ItemFile{
			Name:        fmt.Sprintf("patch.%d.%s.obb", obbVersion, pkg),
			Type:        "patch-obb",
			Size:        patchObb.GetSize(),
			VersionCode: patchObb.GetVersionCode(),
		})
	}
	for _, pack := range meta.GetAssetPacks() {
		app.Files = append(app.Files, ItemFile{
			Name:        pack.GetName(),
			Type:        "asset-pack",
			Size:        pack.GetInfo().GetSize(),
			VersionCode: pack.GetInfo().GetVersionCode(),
		})
	}
	for _, c := range generic.GetCertificateWrapper().GetCertificateSet() {
		app.Certificates = append(app.Certificates, Certificate{SHA1: c.GetSha1(), SHA256: c.GetSha256()})
	}
	return app
}

func developerName(g *pbv2.ItemResponse_GenericMetadata) string {
	if g.GetDeveloperTag().GetName() != "" {
		return g.GetDeveloperTag().GetName()
	}
	if g.GetDeveloperName().GetData() != "" {
		return g.GetDeveloperName().GetData()
	}
	return g.GetDeveloperInfo().GetMetadata().GetName()
}
