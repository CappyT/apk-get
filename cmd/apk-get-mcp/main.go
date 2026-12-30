// SPDX-License-Identifier: GPL-3.0-or-later

package main

import (
	"context"
	"errors"
	"fmt"
	"log"
	"strings"
	"sync"
	"time"

	"github.com/CappyT/apk-get/internal/play"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

type Server struct {
	client *play.Client

	mu            sync.Mutex
	localeClients map[string]*play.Client
}

// clientForLocale validates locale and returns a cached client for it. The
// cached client shares the base client's HTTP transports, account config,
// AdditionalLocales and timeout, with its own per-locale session cache.
func (s *Server) clientForLocale(locale string) (*play.Client, error) {
	if locale == "" {
		return s.client, nil
	}
	loc, err := play.ValidateLocale(locale)
	if err != nil {
		return nil, err
	}
	key := loc.BCP47()
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.localeClients == nil {
		s.localeClients = map[string]*play.Client{}
	}
	if c, ok := s.localeClients[key]; ok {
		return c, nil
	}
	c := s.client.WithLocale(loc)
	s.localeClients[key] = c
	return c, nil
}

const maxDescriptionChars = 4000

func truncateDescription(s string) string {
	runes := []rune(s)
	if len(runes) <= maxDescriptionChars {
		return s
	}
	return string(runes[:maxDescriptionChars]) + "\n...[truncated]"
}

type SearchInput struct {
	Query  string `json:"query" jsonschema:"search text"`
	Limit  int    `json:"limit,omitempty" jsonschema:"maximum number of results, default 10"`
	Locale string `json:"locale,omitempty" jsonschema:"optional locale such as en-US, it-IT, zh-Hant-TW or es-419"`
}

type SearchItem struct {
	PackageName      string  `json:"packageName"`
	DisplayName      string  `json:"displayName"`
	DeveloperName    string  `json:"developerName,omitempty"`
	VersionName      string  `json:"versionName,omitempty"`
	CategoryName     string  `json:"categoryName,omitempty"`
	IconURL          string  `json:"iconUrl,omitempty"`
	RatingAverage    float32 `json:"ratingAverage,omitempty"`
	RatingLabel      string  `json:"ratingLabel,omitempty"`
	RatingCountLabel string  `json:"ratingCountLabel,omitempty"`
	Installs         int64   `json:"installs,omitempty"`
	DownloadString   string  `json:"downloadString,omitempty"`
	Price            string  `json:"price,omitempty"`
	IsFree           bool    `json:"isFree"`
	ContainsAds      bool    `json:"containsAds,omitempty"`
	UpdatedOn        string  `json:"updatedOn,omitempty"`
}

type SearchOutput struct {
	Query string       `json:"query"`
	Apps  []SearchItem `json:"apps"`
}

func (s *Server) search(ctx context.Context, _ *mcp.CallToolRequest, in SearchInput) (*mcp.CallToolResult, SearchOutput, error) {
	if strings.TrimSpace(in.Query) == "" {
		return nil, SearchOutput{}, errors.New("query is required")
	}
	limit := in.Limit
	if limit <= 0 {
		limit = 10
	}
	c, err := s.clientForLocale(in.Locale)
	if err != nil {
		return nil, SearchOutput{}, err
	}
	callCtx, cancel := context.WithTimeout(ctx, 60*time.Second)
	defer cancel()
	apps, err := c.Search(callCtx, in.Query, limit)
	if err != nil {
		return nil, SearchOutput{}, err
	}
	items := make([]SearchItem, 0, len(apps))
	for _, a := range apps {
		items = append(items, SearchItem{
			PackageName:      a.PackageName,
			DisplayName:      a.DisplayName,
			DeveloperName:    a.DeveloperName,
			VersionName:      a.VersionName,
			CategoryName:     a.CategoryName,
			IconURL:          a.IconURL,
			RatingAverage:    a.Rating.Average,
			RatingLabel:      a.Rating.Label,
			RatingCountLabel: a.Rating.CountLabel,
			Installs:         a.Installs,
			DownloadString:   a.DownloadString,
			Price:            a.Price,
			IsFree:           a.IsFree,
			ContainsAds:      a.ContainsAds,
			UpdatedOn:        a.UpdatedOn,
		})
	}
	return nil, SearchOutput{Query: in.Query, Apps: items}, nil
}

type DeviceRefInput struct {
	PackageName string `json:"package_name" jsonschema:"Android package name, e.g. org.mozilla.firefox"`
	Arch        string `json:"arch,omitempty" jsonschema:"target architecture: arm64-v8a, armeabi-v7a, x86_64, x86. Defaults to arm64-v8a when device is omitted"`
	Device      string `json:"device,omitempty" jsonschema:"device profile id from play_devices; its primary ABI sets arch and must match arch when both are set"`
	Locale      string `json:"locale,omitempty" jsonschema:"optional locale such as en-US, it-IT, zh-Hant-TW or es-419"`
}

type AppInfoOutput struct {
	Device play.DeviceProfile `json:"device"`
	App    play.App           `json:"app"`
}

func (s *Server) appInfo(ctx context.Context, _ *mcp.CallToolRequest, in DeviceRefInput) (*mcp.CallToolResult, AppInfoOutput, error) {
	if strings.TrimSpace(in.PackageName) == "" {
		return nil, AppInfoOutput{}, errors.New("package_name is required")
	}
	if err := play.ValidatePackageName(in.PackageName); err != nil {
		return nil, AppInfoOutput{}, err
	}
	arch := in.Arch
	if arch == "" && in.Device == "" {
		arch = "arm64-v8a"
	}
	device, err := play.ResolveDevice(in.Device, arch)
	if err != nil {
		return nil, AppInfoOutput{}, err
	}
	c, err := s.clientForLocale(in.Locale)
	if err != nil {
		return nil, AppInfoOutput{}, err
	}
	callCtx, cancel := context.WithTimeout(ctx, 60*time.Second)
	defer cancel()
	apps, err := c.DetailsForDevice(callCtx, device, []string{in.PackageName})
	if err != nil {
		return nil, AppInfoOutput{}, err
	}
	for _, app := range apps {
		if app.PackageName == in.PackageName {
			app.Description = truncateDescription(app.Description)
			return nil, AppInfoOutput{Device: device, App: app}, nil
		}
	}
	return nil, AppInfoOutput{}, &play.PlayError{Code: 404, Kind: "not found", Reason: "no app details for package " + in.PackageName}
}

type FilesOutput struct {
	Device   play.DeviceProfile `json:"device"`
	App      play.App           `json:"app"`
	Delivery *play.Delivery     `json:"delivery"`
}

func (s *Server) files(ctx context.Context, _ *mcp.CallToolRequest, in DeviceRefInput) (*mcp.CallToolResult, FilesOutput, error) {
	if strings.TrimSpace(in.PackageName) == "" {
		return nil, FilesOutput{}, errors.New("package_name is required")
	}
	if err := play.ValidatePackageName(in.PackageName); err != nil {
		return nil, FilesOutput{}, err
	}
	arch := in.Arch
	if arch == "" && in.Device == "" {
		arch = "arm64-v8a"
	}
	device, err := play.ResolveDevice(in.Device, arch)
	if err != nil {
		return nil, FilesOutput{}, err
	}
	c, err := s.clientForLocale(in.Locale)
	if err != nil {
		return nil, FilesOutput{}, err
	}
	callCtx, cancel := context.WithTimeout(ctx, 60*time.Second)
	defer cancel()
	apps, err := c.DetailsForDevice(callCtx, device, []string{in.PackageName})
	if err != nil {
		return nil, FilesOutput{}, err
	}
	var app *play.App
	for i := range apps {
		if apps[i].PackageName == in.PackageName {
			app = &apps[i]
			break
		}
	}
	if app == nil {
		return nil, FilesOutput{}, &play.PlayError{Code: 404, Kind: "not found", Reason: "no app details for package " + in.PackageName}
	}
	delivery, err := c.ResolveDelivery(callCtx, device, app.PackageName, app.VersionCode, app.OfferType, "", "")
	if err != nil {
		return nil, FilesOutput{}, err
	}
	filesApp := *app
	filesApp.Description = ""
	return nil, FilesOutput{Device: device, App: filesApp, Delivery: delivery}, nil
}

type DownloadInput struct {
	PackageName string `json:"package_name" jsonschema:"Android package name"`
	Arch        string `json:"arch,omitempty" jsonschema:"target architecture: arm64-v8a, armeabi-v7a, x86_64, x86. Defaults to arm64-v8a when device is omitted"`
	Device      string `json:"device,omitempty" jsonschema:"device profile id from play_devices; its primary ABI sets arch and must match arch when both are set"`
	Destination string `json:"destination,omitempty" jsonschema:"base directory for downloads; files go to <destination>/<package>/<versionCode>-<arch>/"`
	IncludeObbs bool   `json:"include_obbs,omitempty" jsonschema:"also download OBB expansion files"`
	VersionCode int64  `json:"version_code,omitempty" jsonschema:"optional version code override"`
	Locale      string `json:"locale,omitempty" jsonschema:"optional locale such as en-US, it-IT, zh-Hant-TW or es-419"`
}

func (s *Server) download(ctx context.Context, _ *mcp.CallToolRequest, in DownloadInput) (*mcp.CallToolResult, *play.DownloadResult, error) {
	if strings.TrimSpace(in.PackageName) == "" {
		return nil, nil, errors.New("package_name is required")
	}
	if err := play.ValidatePackageName(in.PackageName); err != nil {
		return nil, nil, err
	}
	arch := in.Arch
	if arch == "" && in.Device == "" {
		arch = "arm64-v8a"
	}
	c, err := s.clientForLocale(in.Locale)
	if err != nil {
		return nil, nil, err
	}
	callCtx, cancel := context.WithTimeout(ctx, 30*time.Minute)
	defer cancel()
	res, err := c.Download(callCtx, play.DownloadOptions{
		PackageName: in.PackageName,
		Arch:        arch,
		DeviceID:    in.Device,
		Destination: in.Destination,
		VersionCode: in.VersionCode,
		IncludeObbs: in.IncludeObbs,
	})
	if err != nil {
		return nil, nil, err
	}
	return nil, res, nil
}

type DevicesOutput struct {
	Architectures []string             `json:"architectures"`
	Devices       []play.DeviceProfile `json:"devices"`
}

func (s *Server) devices(_ context.Context, _ *mcp.CallToolRequest, _ struct{}) (*mcp.CallToolResult, DevicesOutput, error) {
	return nil, DevicesOutput{Architectures: play.SupportedArchitectures, Devices: play.LoadDevices()}, nil
}

// recoverHandler turns a handler panic into a tool error so one bad request
// cannot terminate the stdio server process.
func recoverHandler[In, Out any](fn func(context.Context, *mcp.CallToolRequest, In) (*mcp.CallToolResult, Out, error)) func(context.Context, *mcp.CallToolRequest, In) (*mcp.CallToolResult, Out, error) {
	return func(ctx context.Context, req *mcp.CallToolRequest, in In) (res *mcp.CallToolResult, out Out, err error) {
		defer func() {
			if r := recover(); r != nil {
				var zero Out
				res, out, err = nil, zero, fmt.Errorf("internal error: %v", r)
			}
		}()
		return fn(ctx, req, in)
	}
}

func main() {
	server := &Server{client: play.NewClient(play.Options{}), localeClients: map[string]*play.Client{}}
	srv := mcp.NewServer(&mcp.Implementation{Name: "apk-get", Version: "0.1.0"}, nil)

	mcp.AddTool(srv, &mcp.Tool{
		Name:        "play_search",
		Description: "Search the Google Play Store (anonymous web search) and return app metadata.",
	}, recoverHandler(server.search))
	mcp.AddTool(srv, &mcp.Tool{
		Name:        "play_app_info",
		Description: "Get app details from Google Play for a package, optionally for a specific architecture or device profile.",
	}, recoverHandler(server.appInfo))
	mcp.AddTool(srv, &mcp.Tool{
		Name:        "play_files",
		Description: "Resolve the APK/split/OBB download list Play would serve for a package on an architecture or device, without downloading.",
	}, recoverHandler(server.files))
	mcp.AddTool(srv, &mcp.Tool{
		Name:        "play_download",
		Description: "Download the base APK and all matching splits for a package and architecture (arm64-v8a, armeabi-v7a, x86_64, x86) into <destination>/<package>/<versionCode>-<arch>/ and verify hashes.",
	}, recoverHandler(server.download))
	mcp.AddTool(srv, &mcp.Tool{
		Name:        "play_devices",
		Description: "List supported architectures and bundled device profiles (model, SDK, advertised ABIs).",
	}, recoverHandler(server.devices))

	if err := srv.Run(context.Background(), &mcp.StdioTransport{}); err != nil {
		log.Fatal(err)
	}
}
