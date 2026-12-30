// SPDX-License-Identifier: GPL-3.0-or-later

package play

import (
	"crypto/sha256"
	"embed"
	"encoding/hex"
	"errors"
	"fmt"
	"path"
	"sort"
	"strconv"
	"strings"
	"sync"
)

//go:embed devices/*.properties
var deviceFS embed.FS

// DeviceProfile is one spoofed device configuration. Play chooses the delivered
// split APKs (ABI, screen density, language) from these values.
type DeviceProfile struct {
	ID    string            `json:"id"`
	Name  string            `json:"name"`
	Props map[string]string `json:"-"`

	Platforms []string `json:"platforms"`
	SDK       int      `json:"sdk"`
	Model     string   `json:"model"`
	Brand     string   `json:"brand"`
}

func (d DeviceProfile) Property(key string) string { return d.Props[key] }

func (d DeviceProfile) Int(key string) int {
	v, _ := strconv.Atoi(d.Props[key])
	return v
}

func (d DeviceProfile) Int64(key string) int64 {
	v, _ := strconv.ParseInt(d.Props[key], 10, 64)
	return v
}

func (d DeviceProfile) Fingerprint() string {
	keys := make([]string, 0, len(d.Props))
	for k := range d.Props {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	var b strings.Builder
	for i, k := range keys {
		if i > 0 {
			b.WriteByte('\n')
		}
		b.WriteString(k)
		b.WriteByte('=')
		b.WriteString(d.Props[k])
	}
	sum := sha256.Sum256([]byte(b.String()))
	return hex.EncodeToString(sum[:])
}

func newDevice(id string, props map[string]string) DeviceProfile {
	name := props["UserReadableName"]
	if name == "" {
		name = id
	}
	var platforms []string
	for _, p := range strings.Split(props["Platforms"], ",") {
		if p = strings.TrimSpace(p); p != "" {
			platforms = append(platforms, p)
		}
	}
	sdk, _ := strconv.Atoi(props["Build.VERSION.SDK_INT"])
	return DeviceProfile{
		ID:        id,
		Name:      name,
		Props:     props,
		Platforms: platforms,
		SDK:       sdk,
		Model:     props["Build.MODEL"],
		Brand:     props["Build.BRAND"],
	}
}

func parseProperties(data string) map[string]string {
	props := map[string]string{}
	for _, line := range strings.Split(data, "\n") {
		line = strings.TrimRight(line, "\r")
		trimmed := strings.TrimSpace(line)
		if trimmed == "" || strings.HasPrefix(trimmed, "#") || strings.HasPrefix(trimmed, "!") {
			continue
		}
		sep := -1
		for i, r := range trimmed {
			if r == '=' || r == ':' {
				sep = i
				break
			}
		}
		if sep < 0 {
			continue
		}
		key := strings.TrimSpace(trimmed[:sep])
		value := strings.TrimSpace(trimmed[sep+1:])
		props[key] = unescapeProperty(value)
	}
	return props
}

func unescapeProperty(s string) string {
	var b strings.Builder
	for i := 0; i < len(s); i++ {
		if s[i] == '\\' && i+1 < len(s) {
			i++
			switch s[i] {
			case 'n':
				b.WriteByte('\n')
			case 'r':
				b.WriteByte('\r')
			case 't':
				b.WriteByte('\t')
			case 'u':
				if i+4 < len(s) {
					if v, err := strconv.ParseUint(s[i+1:i+5], 16, 32); err == nil {
						b.WriteRune(rune(v))
						i += 4
						continue
					}
				}
				b.WriteByte('u')
			default:
				b.WriteByte(s[i])
			}
			continue
		}
		b.WriteByte(s[i])
	}
	return b.String()
}

var (
	profilesOnce  sync.Once
	profilesCache []DeviceProfile
)

func loadProfiles() []DeviceProfile {
	profilesOnce.Do(func() {
		entries, err := deviceFS.ReadDir("devices")
		if err != nil {
			panic(err)
		}
		out := make([]DeviceProfile, 0, len(entries))
		for _, e := range entries {
			if e.IsDir() || !strings.HasSuffix(e.Name(), ".properties") {
				continue
			}
			data, err := deviceFS.ReadFile(path.Join("devices", e.Name()))
			if err != nil {
				panic(err)
			}
			id := strings.TrimSuffix(e.Name(), ".properties")
			out = append(out, newDevice(id, parseProperties(string(data))))
		}
		sort.Slice(out, func(i, j int) bool {
			if out[i].Name == out[j].Name {
				return out[i].ID < out[j].ID
			}
			return out[i].Name < out[j].Name
		})
		profilesCache = out
	})
	return profilesCache
}

func cloneDevice(d DeviceProfile) DeviceProfile {
	cp := d
	cp.Platforms = append([]string(nil), d.Platforms...)
	cp.Props = make(map[string]string, len(d.Props))
	for k, v := range d.Props {
		cp.Props[k] = v
	}
	return cp
}

// LoadDevices returns every bundled device profile sorted by display name.
// Each call returns deep copies; mutating the result does not affect the cache.
func LoadDevices() []DeviceProfile {
	all := loadProfiles()
	out := make([]DeviceProfile, len(all))
	for i, d := range all {
		out[i] = cloneDevice(d)
	}
	return out
}

// DeviceByID returns a deep copy of a bundled profile by its id.
func DeviceByID(id string) (DeviceProfile, bool) {
	for _, d := range loadProfiles() {
		if d.ID == id {
			return cloneDevice(d), true
		}
	}
	return DeviceProfile{}, false
}

// DefaultDevice returns the default profile (Google Pixel 9a, arm64-v8a).
func DefaultDevice() DeviceProfile {
	if d, ok := DeviceByID("px_9a"); ok {
		return d
	}
	return cloneDevice(loadProfiles()[0])
}

// SupportedArchitectures lists the accepted arch values.
var SupportedArchitectures = []string{
	"arm64-v8a",
	"armeabi-v7a",
	"x86_64",
	"x86",
}

func normalizeArch(arch string) string {
	a := strings.ToLower(strings.TrimSpace(arch))
	switch a {
	case "arm64", "arm64-v8a", "arm64_v8a", "aarch64":
		return "arm64-v8a"
	case "arm", "arm32", "armeabi", "armeabi-v7a", "armeabi_v7a", "armv7", "armv7a":
		return "armeabi-v7a"
	case "x86_64", "x64", "amd64":
		return "x86_64"
	case "x86", "i386", "i686", "386":
		return "x86"
	default:
		return ""
	}
}

// canonicalDeviceByArch maps an ABI to a device profile Play serves that ABI
// for. Play picks the delivered split set from the device's fingerprint/model
// catalog; changing only the nativePlatform list of another profile does not
// change the delivered ABI.
var canonicalDeviceByArch = map[string]string{
	"arm64-v8a":   "px_9a",
	"armeabi-v7a": "rm_5_pro",
	"x86_64":      "acer_googlebook_14_moonstone",
	"x86":         "nexus_player_x86",
}

// DeviceForArch resolves an architecture name to the bundled device profile
// Play delivers that ABI for.
func DeviceForArch(arch string) (DeviceProfile, error) {
	a := normalizeArch(arch)
	if a == "" {
		return DeviceProfile{}, fmt.Errorf("unsupported architecture %q (supported: %s)", arch, strings.Join(SupportedArchitectures, ", "))
	}
	id, ok := canonicalDeviceByArch[a]
	if !ok {
		return DeviceProfile{}, errors.New("no device profile for architecture " + arch)
	}
	d, ok := DeviceByID(id)
	if !ok {
		return DeviceProfile{}, fmt.Errorf("bundled device profile %q missing", id)
	}
	return d, nil
}
