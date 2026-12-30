// SPDX-License-Identifier: GPL-3.0-or-later

package main

import (
	"testing"

	"github.com/CappyT/apk-get/internal/play"
)

func TestClientLocaleValidation(t *testing.T) {
	t.Setenv("APK_GET_LOCALE", "")
	if _, err := client("-"); err == nil {
		t.Fatal("client accepted invalid locale -")
	}
	if _, err := client("_"); err == nil {
		t.Fatal("client accepted invalid locale _")
	}
	c, err := client("zh-Hant-TW")
	if err != nil || c.Locale.BCP47() != "zh-Hant-TW" {
		t.Fatalf("client zh-Hant-TW = %v, %v", c, err)
	}
	t.Setenv("APK_GET_LOCALE", "_")
	if _, err := client(""); err == nil {
		t.Fatal("client accepted invalid APK_GET_LOCALE")
	}
	t.Setenv("APK_GET_LOCALE", "it-IT")
	c, err = client("")
	if err != nil || c.Locale.BCP47() != "it-IT" {
		t.Fatalf("client env locale = %v, %v", c, err)
	}
}

func TestCompactSearch(t *testing.T) {
	apps := []play.App{{
		PackageName:   "org.mozilla.firefox",
		DisplayName:   "Firefox",
		DeveloperName: "Mozilla",
		Description:   "long description",
		VersionName:   "1.0",
		Rating:        play.Rating{Average: 4.5, Label: "4.5", CountLabel: "1M"},
		Installs:      1000,
		IsFree:        true,
	}}
	items := compactSearch(apps)
	if len(items) != 1 {
		t.Fatalf("items = %+v", items)
	}
	got := items[0]
	if got.PackageName != "org.mozilla.firefox" || got.DisplayName != "Firefox" || got.DeveloperName != "Mozilla" ||
		got.VersionName != "1.0" || got.RatingAverage != 4.5 || got.RatingLabel != "4.5" ||
		got.RatingCountLabel != "1M" || got.Installs != 1000 || !got.IsFree {
		t.Fatalf("compact item = %+v", got)
	}
}
