// SPDX-License-Identifier: GPL-3.0-or-later

package play

import (
	"context"
	"crypto/sha1"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strings"
)

// DownloadOptions selects what to download and where.
type DownloadOptions struct {
	PackageName     string
	Arch            string
	DeviceID        string
	Destination     string
	VersionCode     int64
	OfferType       int
	IncludeObbs     bool
	CertificateHash string
}

type DownloadedFile struct {
	Name        string `json:"name"`
	Path        string `json:"path"`
	Type        string `json:"type"`
	Split       string `json:"split,omitempty"`
	Size        int64  `json:"size"`
	SHA1        string `json:"sha1,omitempty"`
	SHA256      string `json:"sha256,omitempty"`
	Verified    bool   `json:"verified"`
	SizeChecked bool   `json:"sizeChecked,omitempty"`
	Reused      bool   `json:"reused,omitempty"`
}

type DownloadResult struct {
	PackageName string           `json:"packageName"`
	DisplayName string           `json:"displayName,omitempty"`
	VersionName string           `json:"versionName,omitempty"`
	VersionCode int64            `json:"versionCode"`
	Arch        string           `json:"arch"`
	Device      string           `json:"device"`
	Directory   string           `json:"directory"`
	TotalBytes  int64            `json:"totalBytes"`
	Files       []DownloadedFile `json:"files"`
}

var packageNameRe = regexp.MustCompile(`^[A-Za-z][A-Za-z0-9_]*(\.[A-Za-z0-9_]+)+$`)

// ValidatePackageName checks an Android package name before it is used in a
// path or Play query.
func ValidatePackageName(pkg string) error {
	if !packageNameRe.MatchString(pkg) {
		return fmt.Errorf("invalid package name %q", pkg)
	}
	return nil
}

// DefaultDownloadDir returns APK_GET_DOWNLOAD_DIR or ~/Downloads/apk-get.
func DefaultDownloadDir() string {
	if d := os.Getenv("APK_GET_DOWNLOAD_DIR"); d != "" {
		return d
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return "apk-get-downloads"
	}
	return filepath.Join(home, "Downloads", "apk-get")
}

// ResolveDevice picks the device profile for a download request from the
// explicit device id and/or the arch name. An explicit device must have the
// requested architecture as its primary ABI, because Play selects splits from
// the device identity, not from a header override.
func ResolveDevice(deviceID, arch string) (DeviceProfile, error) {
	if arch == "" {
		if deviceID == "" {
			return DefaultDevice(), nil
		}
		d, ok := DeviceByID(deviceID)
		if !ok {
			return DeviceProfile{}, fmt.Errorf("unknown device %q", deviceID)
		}
		return d, nil
	}
	a := normalizeArch(arch)
	if a == "" {
		return DeviceProfile{}, fmt.Errorf("unsupported architecture %q (supported: %s)", arch, strings.Join(SupportedArchitectures, ", "))
	}
	if deviceID != "" {
		d, ok := DeviceByID(deviceID)
		if !ok {
			return DeviceProfile{}, fmt.Errorf("unknown device %q", deviceID)
		}
		if len(d.Platforms) == 0 || d.Platforms[0] != a {
			primary := "unknown"
			if len(d.Platforms) > 0 {
				primary = d.Platforms[0]
			}
			return DeviceProfile{}, fmt.Errorf("device %q primary ABI is %s, not %s; omit device to use the %s profile or pick a matching device", deviceID, primary, a, a)
		}
		return d, nil
	}
	return DeviceForArch(a)
}

func withinDir(root, path string) bool {
	rel, err := filepath.Rel(root, path)
	if err != nil || filepath.IsAbs(rel) {
		return false
	}
	return rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator))
}

func validateDeliveredABI(files []File, requestedArch string) error {
	if requestedArch == "" {
		return nil
	}
	for _, f := range files {
		if f.Type != "split" {
			continue
		}
		name := f.Split
		if name == "" {
			name = strings.TrimSuffix(f.Name, ".apk")
		}
		if !strings.HasPrefix(name, "config.") {
			continue
		}
		abi := normalizeArch(strings.TrimPrefix(name, "config."))
		if abi == "" {
			continue
		}
		if abi != requestedArch {
			return fmt.Errorf("Play delivered split %s for ABI %s, requested %s", f.Name, abi, requestedArch)
		}
	}
	return nil
}

// Download fetches the base APK, every split Play delivers for the chosen
// device/architecture, and optionally OBB expansion files.
func (c *Client) Download(ctx context.Context, opts DownloadOptions) (*DownloadResult, error) {
	if opts.PackageName == "" {
		return nil, fmt.Errorf("package_name is required")
	}
	if err := ValidatePackageName(opts.PackageName); err != nil {
		return nil, err
	}
	device, err := ResolveDevice(opts.DeviceID, opts.Arch)
	if err != nil {
		return nil, err
	}

	destRoot := opts.Destination
	if destRoot == "" {
		destRoot = DefaultDownloadDir()
	}
	destRootAbs, err := filepath.Abs(destRoot)
	if err != nil {
		return nil, err
	}
	destRoot = filepath.Clean(destRootAbs)
	pkgDir := filepath.Join(destRoot, opts.PackageName)
	if !withinDir(destRoot, pkgDir) {
		return nil, fmt.Errorf("package path escapes destination")
	}

	versionCode := opts.VersionCode
	offerType := opts.OfferType
	var displayName, versionName string
	if versionCode == 0 || offerType == 0 {
		apps, _, err := c.detailsForDevice(ctx, device, []string{opts.PackageName})
		if err != nil {
			if versionCode == 0 {
				return nil, err
			}
		} else {
			found := false
			for i := range apps {
				if apps[i].PackageName == opts.PackageName {
					found = true
					if versionCode == 0 {
						versionCode = apps[i].VersionCode
					}
					if offerType == 0 {
						offerType = apps[i].OfferType
					}
					displayName = apps[i].DisplayName
					versionName = apps[i].VersionName
					break
				}
			}
			if !found && versionCode == 0 {
				return nil, &PlayError{Code: 404, Kind: "not found", Reason: "no app details for package " + opts.PackageName}
			}
		}
	}
	if offerType == 0 {
		offerType = 1
	}

	delivery, err := c.ResolveDelivery(ctx, device, opts.PackageName, versionCode, offerType, normalizeCertHash(opts.CertificateHash), "")
	if err != nil {
		return nil, err
	}

	servedVersion := versionCode
	if delivery.ServedVersionCode != 0 {
		if opts.VersionCode != 0 && opts.VersionCode != delivery.ServedVersionCode {
			return nil, &PlayError{
				Code:   -1,
				Kind:   "version mismatch",
				Reason: fmt.Sprintf("requested version code %d but Play served %d", opts.VersionCode, delivery.ServedVersionCode),
			}
		}
		servedVersion = delivery.ServedVersionCode
	}

	requestedArch := normalizeArch(opts.Arch)
	if err := validateDeliveredABI(delivery.Files, requestedArch); err != nil {
		return nil, err
	}

	archLabel := requestedArch
	if archLabel == "" {
		if len(device.Platforms) > 0 {
			if a := normalizeArch(device.Platforms[0]); a != "" {
				archLabel = a
			} else {
				archLabel = device.Platforms[0]
			}
		} else {
			archLabel = device.ID
		}
	}
	if err := os.MkdirAll(destRoot, 0o755); err != nil {
		return nil, err
	}
	rootResolved, err := filepath.EvalSymlinks(destRoot)
	if err != nil {
		return nil, err
	}
	pkgDir = filepath.Join(rootResolved, opts.PackageName)
	if err := os.MkdirAll(pkgDir, 0o755); err != nil {
		return nil, err
	}
	pkgResolved, err := filepath.EvalSymlinks(pkgDir)
	if err != nil {
		return nil, err
	}
	if !withinDir(rootResolved, pkgResolved) {
		return nil, fmt.Errorf("package directory escapes destination")
	}
	dir := filepath.Join(pkgResolved, fmt.Sprintf("%d-%s", servedVersion, archLabel))
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return nil, err
	}
	dirResolved, err := filepath.EvalSymlinks(dir)
	if err != nil {
		return nil, err
	}
	if !withinDir(rootResolved, dirResolved) {
		return nil, fmt.Errorf("download directory escapes destination")
	}
	dir = dirResolved

	result := &DownloadResult{
		PackageName: opts.PackageName,
		DisplayName: displayName,
		VersionName: versionName,
		VersionCode: servedVersion,
		Arch:        archLabel,
		Device:      device.ID,
		Directory:   dir,
	}

	for _, f := range delivery.Files {
		if (f.Type == "obb" || f.Type == "patch-obb") && !opts.IncludeObbs {
			continue
		}
		if f.URL == "" {
			return nil, fmt.Errorf("Play returned no download URL for %s", f.Name)
		}
		name := filepath.Base(f.Name)
		if name == "" || name == "." || name == ".." {
			return nil, fmt.Errorf("invalid file name %q", f.Name)
		}
		path := filepath.Join(dir, name)
		if !withinDir(dir, path) {
			return nil, fmt.Errorf("file path escapes download directory for %s", f.Name)
		}
		reused, err := c.downloadOne(ctx, device, delivery, f, path)
		if err != nil {
			return nil, fmt.Errorf("download %s: %w", f.Name, err)
		}
		hasHash := f.SHA256 != "" || f.SHA1 != ""
		result.Files = append(result.Files, DownloadedFile{
			Name:        name,
			Path:        path,
			Type:        f.Type,
			Split:       f.Split,
			Size:        f.Size,
			SHA1:        f.SHA1,
			SHA256:      f.SHA256,
			Verified:    hasHash,
			SizeChecked: f.Size > 0 || !hasHash,
			Reused:      reused,
		})
		result.TotalBytes += f.Size
	}
	return result, nil
}

func verifyFile(path string, f File) bool {
	st, err := os.Stat(path)
	if err != nil || st.IsDir() {
		return false
	}
	if f.Size > 0 && st.Size() != f.Size {
		return false
	}
	if f.SHA256 != "" {
		return hashFile(path, "sha256") == strings.ToLower(f.SHA256)
	}
	if f.SHA1 != "" {
		return hashFile(path, "sha1") == strings.ToLower(f.SHA1)
	}
	if f.Size == 0 {
		return st.Size() == 0
	}
	return true
}

func hashFile(path, alg string) string {
	fh, err := os.Open(path)
	if err != nil {
		return ""
	}
	defer fh.Close()
	var h io.Writer
	var sum func() []byte
	switch alg {
	case "sha256":
		s := sha256.New()
		h = s
		sum = func() []byte { return s.Sum(nil) }
	default:
		s := sha1.New()
		h = s
		sum = func() []byte { return s.Sum(nil) }
	}
	if _, err := io.Copy(h, fh); err != nil {
		return ""
	}
	return hex.EncodeToString(sum())
}

// downloadOne downloads a file to a unique temporary path in the destination
// directory, verifies its hash/size, and renames it into place. An existing
// verified file is reused.
func (c *Client) downloadOne(ctx context.Context, device DeviceProfile, delivery *Delivery, f File, dest string) (bool, error) {
	if verifyFile(dest, f) {
		return true, nil
	}
	dir := filepath.Dir(dest)
	base := filepath.Base(dest)
	tmpFile, err := os.CreateTemp(dir, base+".*.tmp")
	if err != nil {
		return false, err
	}
	tmp := tmpFile.Name()
	kept := false
	defer func() {
		if !kept {
			_ = os.Remove(tmp)
		}
	}()

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, f.URL, nil)
	if err != nil {
		tmpFile.Close()
		return false, sanitizeTransportError(http.MethodGet, f.URL, err)
	}
	req.Header.Set("User-Agent", userAgentDalvik(device))
	if len(delivery.Cookies) > 0 {
		parts := make([]string, 0, len(delivery.Cookies))
		for k, v := range delivery.Cookies {
			parts = append(parts, k+"="+v)
		}
		req.Header.Set("Cookie", strings.Join(parts, "; "))
	}
	resp, err := c.downloadHTTP.Do(req)
	if err != nil {
		tmpFile.Close()
		return false, sanitizeTransportError(http.MethodGet, f.URL, err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
		tmpFile.Close()
		return false, errorForStatus(resp.StatusCode, sanitizeErrorBody(body))
	}
	if _, err := io.Copy(tmpFile, resp.Body); err != nil {
		tmpFile.Close()
		return false, sanitizeTransportError(http.MethodGet, f.URL, err)
	}
	if err := tmpFile.Close(); err != nil {
		return false, err
	}
	_ = os.Chmod(tmp, 0o644)
	if !verifyFile(tmp, f) {
		return false, fmt.Errorf("hash or size mismatch for %s", f.Name)
	}
	if err := os.Rename(tmp, dest); err != nil {
		return false, err
	}
	kept = true
	return false, nil
}
