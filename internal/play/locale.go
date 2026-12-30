// SPDX-License-Identifier: GPL-3.0-or-later

package play

import (
	"fmt"
	"strings"
)

// Locale is a language, an optional script and a region, e.g. en-US or zh-Hant-TW.
type Locale struct {
	Language string `json:"language"`
	Script   string `json:"script,omitempty"`
	Country  string `json:"country"`
}

func isAlpha(s string, min, max int) bool {
	if len(s) < min || len(s) > max {
		return false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		if (c < 'a' || c > 'z') && (c < 'A' || c > 'Z') {
			return false
		}
	}
	return true
}

func isDigits(s string, n int) bool {
	if len(s) != n {
		return false
	}
	for i := 0; i < len(s); i++ {
		if s[i] < '0' || s[i] > '9' {
			return false
		}
	}
	return true
}

// ValidateLocale parses and validates a BCP 47 locale such as en-US, en_US,
// zh-Hant-TW or es-419. Language is 2-3 letters, the optional script is 4
// letters and the optional region is 2 letters or 3 digits. A tag without a
// region uses US unless a script is present.
func ValidateLocale(s string) (Locale, error) {
	if s == "" {
		return Locale{Language: "en", Country: "US"}, nil
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		if c == '-' || c == '_' || (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9') {
			continue
		}
		return Locale{}, fmt.Errorf("invalid locale %q", s)
	}
	parts := strings.Split(strings.ReplaceAll(s, "_", "-"), "-")
	if len(parts) == 0 || len(parts) > 3 {
		return Locale{}, fmt.Errorf("invalid locale %q", s)
	}
	for _, part := range parts {
		if part == "" {
			return Locale{}, fmt.Errorf("invalid locale %q", s)
		}
	}
	if !isAlpha(parts[0], 2, 3) {
		return Locale{}, fmt.Errorf("invalid locale %q: language must be 2-3 letters", s)
	}
	loc := Locale{Language: strings.ToLower(parts[0])}
	idx := 1
	if idx < len(parts) && isAlpha(parts[idx], 4, 4) {
		script := strings.ToLower(parts[idx])
		loc.Script = strings.ToUpper(script[:1]) + script[1:]
		idx++
	}
	if idx < len(parts) {
		region := parts[idx]
		if !isAlpha(region, 2, 2) && !isDigits(region, 3) {
			return Locale{}, fmt.Errorf("invalid locale %q: region must be 2 letters or 3 digits", s)
		}
		loc.Country = strings.ToUpper(region)
		idx++
	}
	if idx != len(parts) {
		return Locale{}, fmt.Errorf("invalid locale %q", s)
	}
	if loc.Country == "" && loc.Script == "" {
		loc.Country = "US"
	}
	return loc, nil
}

// ParseLocale accepts the same tags as ValidateLocale and returns en-US for
// invalid input. ParseLocale never panics.
func ParseLocale(s string) Locale {
	loc, err := ValidateLocale(s)
	if err != nil {
		return Locale{Language: "en", Country: "US"}
	}
	return loc
}

// BCP47 matches java.util.Locale.toLanguageTag() for language, script and region.
func (l Locale) BCP47() string {
	parts := make([]string, 0, 3)
	if l.Language != "" {
		parts = append(parts, l.Language)
	}
	if l.Script != "" {
		parts = append(parts, l.Script)
	}
	if l.Country != "" {
		parts = append(parts, l.Country)
	}
	return strings.Join(parts, "-")
}

// JavaString matches java.util.Locale.toString(), used by the checkin locale.
// A script-qualified locale becomes zh_TW_#Hant, as Java formats it.
func (l Locale) JavaString() string {
	var b strings.Builder
	b.WriteString(l.Language)
	if l.Country != "" {
		b.WriteByte('_')
		b.WriteString(l.Country)
	}
	if l.Script != "" {
		b.WriteString("_#")
		b.WriteString(l.Script)
	}
	return b.String()
}

// UserLanguagesString is the X-DFE-UserLanguages form: JavaString without the
// "_#Script" suffix, matching DfeSigner in gplayapi.
func (l Locale) UserLanguagesString() string {
	s := l.JavaString()
	if i := strings.Index(s, "_#"); i >= 0 {
		return s[:i]
	}
	return s
}

func (l Locale) CountryLower() string  { return strings.ToLower(l.Country) }
func (l Locale) LanguageLower() string { return strings.ToLower(l.Language) }
