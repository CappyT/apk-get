// SPDX-License-Identifier: GPL-3.0-or-later

package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"time"

	"github.com/CappyT/apk-get/internal/play"
)

func printJSON(v any) {
	enc := json.NewEncoder(os.Stdout)
	enc.SetIndent("", "  ")
	enc.SetEscapeHTML(false)
	if err := enc.Encode(v); err != nil {
		fatal(err)
	}
}

func fatal(err error) {
	fmt.Fprintln(os.Stderr, "error:", err)
	os.Exit(1)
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

func compactSearch(apps []play.App) []SearchItem {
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
	return items
}

func main() {
	if len(os.Args) < 2 {
		fmt.Fprintln(os.Stderr, "usage: apk-get <search|info|files|download|devices> [flags] [args]")
		os.Exit(2)
	}
	cmd := os.Args[1]
	args := os.Args[2:]
	switch cmd {
	case "search":
		fs := flag.NewFlagSet("search", flag.ExitOnError)
		limit := fs.Int("limit", 10, "maximum results")
		locale := fs.String("locale", "", "locale, e.g. en-US")
		full := fs.Bool("full", false, "include full app metadata (description, certificates, files)")
		fs.Parse(args)
		if fs.NArg() < 1 {
			fatal(fmt.Errorf("search needs a query"))
		}
		c, err := client(*locale)
		if err != nil {
			fatal(err)
		}
		ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
		defer cancel()
		apps, err := c.Search(ctx, fs.Arg(0), *limit)
		if err != nil {
			fatal(err)
		}
		if *full {
			printJSON(apps)
		} else {
			printJSON(compactSearch(apps))
		}
	case "info":
		fs := flag.NewFlagSet("info", flag.ExitOnError)
		arch := fs.String("arch", "", "architecture (arm64-v8a, armeabi-v7a, x86_64, x86)")
		device := fs.String("device", "", "device profile id (must match -arch when both are set)")
		locale := fs.String("locale", "", "locale, e.g. en-US")
		fs.Parse(args)
		if fs.NArg() < 1 {
			fatal(fmt.Errorf("info needs a package name"))
		}
		for _, pkg := range fs.Args() {
			if err := play.ValidatePackageName(pkg); err != nil {
				fatal(err)
			}
		}
		c, err := client(*locale)
		if err != nil {
			fatal(err)
		}
		dev, err := play.ResolveDevice(*device, *arch)
		if err != nil {
			fatal(err)
		}
		ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
		defer cancel()
		apps, err := c.DetailsForDevice(ctx, dev, fs.Args())
		if err != nil {
			fatal(err)
		}
		printJSON(map[string]any{"device": dev, "apps": apps})
	case "files":
		fs := flag.NewFlagSet("files", flag.ExitOnError)
		arch := fs.String("arch", "", "architecture")
		device := fs.String("device", "", "device profile id (must match -arch when both are set)")
		locale := fs.String("locale", "", "locale")
		fs.Parse(args)
		if fs.NArg() < 1 {
			fatal(fmt.Errorf("files needs a package name"))
		}
		if err := play.ValidatePackageName(fs.Arg(0)); err != nil {
			fatal(err)
		}
		c, err := client(*locale)
		if err != nil {
			fatal(err)
		}
		dev, err := play.ResolveDevice(*device, *arch)
		if err != nil {
			fatal(err)
		}
		ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
		defer cancel()
		app := resolveApp(ctx, c, dev, fs.Arg(0))
		delivery, err := c.ResolveDelivery(ctx, dev, app.PackageName, app.VersionCode, app.OfferType, "", "")
		if err != nil {
			fatal(err)
		}
		app.Description = ""
		printJSON(map[string]any{"device": dev, "app": app, "delivery": delivery})
	case "download":
		fs := flag.NewFlagSet("download", flag.ExitOnError)
		arch := fs.String("arch", "", "architecture (arm64-v8a, armeabi-v7a, x86_64, x86)")
		device := fs.String("device", "", "device profile id (its primary ABI sets arch; must match -arch when both are set)")
		out := fs.String("out", "", "destination base directory")
		obbs := fs.Bool("obbs", false, "also download OBB expansion files")
		vc := fs.Int64("version-code", 0, "version code override")
		locale := fs.String("locale", "", "locale")
		fs.Parse(args)
		if fs.NArg() < 1 {
			fatal(fmt.Errorf("download needs a package name"))
		}
		if err := play.ValidatePackageName(fs.Arg(0)); err != nil {
			fatal(err)
		}
		c, err := client(*locale)
		if err != nil {
			fatal(err)
		}
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Minute)
		defer cancel()
		res, err := c.Download(ctx, play.DownloadOptions{
			PackageName: fs.Arg(0),
			Arch:        *arch,
			DeviceID:    *device,
			Destination: *out,
			VersionCode: *vc,
			IncludeObbs: *obbs,
		})
		if err != nil {
			fatal(err)
		}
		printJSON(res)
	case "devices":
		printJSON(map[string]any{
			"architectures": play.SupportedArchitectures,
			"devices":       play.LoadDevices(),
		})
	default:
		fatal(fmt.Errorf("unknown command %q", cmd))
	}
}

func client(locale string) (*play.Client, error) {
	if locale == "" {
		locale = os.Getenv("APK_GET_LOCALE")
	}
	if locale != "" {
		if _, err := play.ValidateLocale(locale); err != nil {
			return nil, err
		}
	}
	return play.NewClient(play.Options{Locale: locale}), nil
}

// resolveApp fetches app details for a package on a device for the files command.
func resolveApp(ctx context.Context, c *play.Client, dev play.DeviceProfile, pkg string) play.App {
	apps, err := c.DetailsForDevice(ctx, dev, []string{pkg})
	if err != nil {
		fatal(err)
	}
	for _, a := range apps {
		if a.PackageName == pkg {
			return a
		}
	}
	fatal(&play.PlayError{Code: 404, Kind: "not found", Reason: "no app details for package " + pkg})
	return play.App{}
}
