// SPDX-License-Identifier: GPL-3.0-or-later

package play

import (
	"context"
	"os"
	"strings"
	"testing"
	"time"
)

// TestLivePlay runs real Play Store requests when APK_GET_LIVE=1.
func TestLivePlay(t *testing.T) {
	if os.Getenv("APK_GET_LIVE") != "1" {
		t.Skip("set APK_GET_LIVE=1 to run live Play Store tests")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 120*time.Second)
	defer cancel()
	c := NewClient(Options{Locale: "en-US"})

	apps, err := c.Search(ctx, "firefox", 3)
	if err != nil {
		t.Fatalf("search: %v", err)
	}
	if len(apps) == 0 || apps[0].PackageName == "" || apps[0].DisplayName == "" {
		t.Fatalf("search returned no mapped apps: %+v", apps)
	}
	t.Logf("search first = %s (%s)", apps[0].PackageName, apps[0].DisplayName)

	app, err := c.Details(ctx, "org.mozilla.firefox")
	if err != nil {
		t.Fatalf("details: %v", err)
	}
	if app.VersionCode <= 0 || app.OfferType == 0 || app.DisplayName == "" {
		t.Fatalf("details incomplete: %+v", app)
	}
	t.Logf("details %s vc=%d offer=%d files=%d", app.PackageName, app.VersionCode, app.OfferType, len(app.Files))

	want := map[string]string{
		"arm64-v8a":   "config.arm64_v8a.apk",
		"armeabi-v7a": "config.armeabi_v7a.apk",
		"x86_64":      "config.x86_64.apk",
		"x86":         "config.x86.apk",
	}
	for arch, splitName := range want {
		device, err := DeviceForArch(arch)
		if err != nil {
			t.Fatalf("device for %s: %v", arch, err)
		}
		// Maps ships native splits for every ABI, unlike Firefox for the old x86 device.
		mapsApp, err := c.DetailsForDevice(ctx, device, []string{"com.google.android.apps.maps"})
		if err != nil || len(mapsApp) == 0 {
			t.Fatalf("maps details on %s: %v", arch, err)
		}
		a := mapsApp[0]
		delivery, err := c.ResolveDelivery(ctx, device, a.PackageName, a.VersionCode, a.OfferType, "", "")
		if err != nil {
			t.Fatalf("delivery %s: %v", arch, err)
		}
		found := false
		for _, f := range delivery.Files {
			if strings.Contains(f.Name, splitName) {
				found = true
			}
		}
		if !found {
			var names []string
			for _, f := range delivery.Files {
				names = append(names, f.Name)
			}
			t.Fatalf("arch %s delivery missing %s, got %v", arch, splitName, names)
		}
		t.Logf("arch %s device=%s files=%d", arch, device.ID, len(delivery.Files))
	}
}
