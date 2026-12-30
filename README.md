# apk-get

Go client and MCP server for Google Play. Search apps, fetch app details, list the files Play would serve for a package, and download the base APK plus the split APKs for a chosen ABI.

The Play protocol is ported from Aurora Store's `gplayapi` 4.0.1 (`425156ec0f96de17a07e97a3fee2735b54cff172`):

- Anonymous lane: checkin and device config on `play.googleapis.com`, `X-PS-RH` signed `getItems`, anonymous `delivery`.
- Web lane: `play.google.com` `batchexecute` RPCs for search (`lGYRle`) and app metadata (`Ws7gDc`).
- Optional account lane: exchange an AAS token or use a Play auth token on `android.clients.google.com/auth`, then `acquire`, `purchase` and authenticated `delivery`.

Search, free app details and downloads work without a Google account.

## Build

Go 1.25 or newer.

```sh
make build       # bin/apk-get and bin/apk-get-mcp
make test        # unit tests, no network
make live-test   # live Play Store test
```

You can also install the binaries with `go install github.com/CappyT/apk-get/cmd/apk-get-mcp@latest` and `go install github.com/CappyT/apk-get/cmd/apk-get@latest`.

Protobuf sources live in `protos/`. Run `make proto` after editing them, with `protoc` and `protoc-gen-go` in `PATH`.

## MCP server

`bin/apk-get-mcp` speaks MCP over stdio. OpenCode example (`~/.config/opencode/opencode.json`):

```json
{
  "mcp": {
    "servers": {
      "apk-get": {
        "type": "local",
        "command": ["/path/to/apk-get/bin/apk-get-mcp"]
      }
    }
  }
}
```

Tools:

| Tool | Input | Output |
|---|---|---|
| `play_search` | `query`, optional `limit` (default 10), `locale` | Apps with package, name, developer, rating, installs, icon and price |
| `play_app_info` | `package_name`, optional `arch`, `device`, `locale` | `getItems` metadata for the resolved device: version, size, rating, certificates, file list. `description` is capped at 4000 characters |
| `play_files` | `package_name`, optional `arch`, `device`, `locale` | Device, app summary and the delivery file list with names, types, sizes and hashes. Signed URLs and cookies are omitted |
| `play_download` | `package_name`, optional `arch`, `device`, `destination`, `include_obbs`, `version_code`, `locale` | Downloads base APK, splits and optional OBBs into `<destination>/<package>/<versionCode>-<arch>/`. Verifies hashes, reuses verified files, writes through a unique temp file |
| `play_devices` | none | Supported architectures and bundled device profiles |

Defaults: `arch` is `arm64-v8a` when neither `arch` nor `device` is set. `destination` defaults to `$APK_GET_DOWNLOAD_DIR` or `~/Downloads/apk-get`.

## Architectures

Play chooses the ABI splits from the device fingerprint, model and hardware. Editing the ABI list on a profile does not change the splits Play returns for that hardware. Each architecture maps to a bundled device profile:

| `arch` (aliases) | Device profile | Split |
|---|---|---|
| `arm64-v8a` (`arm64`, `aarch64`) | `px_9a`, Google Pixel 9a, Android 15 | `config.arm64_v8a.apk` |
| `armeabi-v7a` (`arm`, `arm32`, `armeabi`) | `rm_5_pro`, Realme 5 Pro, Android 10 | `config.armeabi_v7a.apk` |
| `x86_64` (`x64`, `amd64`) | `acer_googlebook_14_moonstone`, x86_64 Chromebook (SDK 35, release 17) | `config.x86_64.apk` |
| `x86` (`i386`, `i686`) | `nexus_player_x86`, Google Nexus Player, Android 8.0 | `config.x86.apk` |

- The `x86` profile runs Android 8.0 (SDK 26). Apps that require a newer version return delivery status 2. Apps that still ship an `x86` split, such as Google Maps, download correctly.
- `google_kiwi_x86_64` ("Google Play Games on PC") is bundled, but Play refuses several phone apps on it. The default for `x86_64` is the Acer Chromebook profile.
- A split app downloads several files: `base.apk`, `config.<abi>.apk`, density splits such as `config.xxhdpi.apk`, language splits such as `config.en.apk`. Install all files in one directory together, for example with `adb install-multiple`. Play does not serve a single universal APK for app bundles.
- Passing both `device` and `arch` requires the device's primary ABI to match `arch`. Omit `device` to use the profile for the architecture.
- With only `device`, the download directory label comes from the device's primary ABI. The served version code names the directory; an explicit `version_code` that differs from the served version returns an error.
- With `arch`, delivered `config.<abi>` splits must match it, and an unexpected ABI split is rejected.
- Extra locales can be sent through `AdditionalLocales` in `play.Options` (Go API), which fetches extra `config.<lang>` splits.

## CLI

```sh
bin/apk-get search -limit 5 firefox
bin/apk-get info -arch arm64-v8a org.mozilla.firefox
bin/apk-get files -arch x86 com.google.android.apps.maps
bin/apk-get download -arch armeabi-v7a com.google.android.apps.nbu.files
bin/apk-get download -device nexus_player_x86 -out ~/apks com.google.android.apps.maps
bin/apk-get devices
```

Flags must precede the package argument. Output is JSON. `search` prints compact results by default; add `-full` for descriptions, certificates and files. `files` omits signed URLs and cookies.

Download results include `verified` (true when a Play hash was checked) and `sizeChecked` (true when the size was checked). Downloads restart from zero into a unique temp file, without HTTP Range resume, and rename the file after verification.

## Environment

| Variable | Purpose |
|---|---|
| `APK_GET_LOCALE` | Default locale, for example `en-US`, `it-IT`, `zh-Hant-TW` or `es-419`. Invalid values are rejected by the CLI; the Go client falls back to `en-US` |
| `APK_GET_DOWNLOAD_DIR` | Default download base directory |
| `PLAY_EMAIL` | Google account email, enables the account lane |
| `PLAY_AAS_TOKEN` | AAS token, exchanged for a Play OAuth token |
| `PLAY_AUTH_TOKEN` | Play OAuth token used directly |

With `PLAY_EMAIL` and one token set, the client sends the account token in `getItems` (`play_app_info` and `play_files`), keeps `play_search` on the web lane, and runs `acquire`, `purchase` and authenticated `delivery` for downloads. Paid and owned apps need an account. On `/purchase`, only the expected HTTP 400 is ignored; 401, 403, 429, 5xx, transport and context errors propagate.

## Limits

- The endpoints are reverse-engineered and can change.
- Anonymous delivery serves free apps. Geo-restricted, removed and paid apps return Play status errors (2, 7, 3).
- Binary patches (`bvc`, `bda`, `bf`), Play Asset Delivery inside split installs, reviews and library calls are not implemented.
- The `x86` profile is limited by its Android 8.0 device identity.

## Layout

```text
cmd/apk-get/            CLI
cmd/apk-get-mcp/        MCP stdio server
internal/play/          checkin, signing, getItems, web search, delivery, download
internal/play/devices/  embedded device profiles
internal/play/pb/       generated protobuf code (v1 GSF, v2 Play)
protos/                 proto sources from gplayapi 4.0.1
scripts/gen-proto.sh    protobuf regeneration
```

## License

GPL-3.0-or-later. The files in `protos/`, the device profiles and the client constants come from [AuroraOSS/gplayapi](https://gitlab.com/AuroraOSS/gplayapi) 4.0.1 and [AuroraOSS/AuroraStore](https://gitlab.com/AuroraOSS/AuroraStore), both GPL-3.0-or-later. This project is not affiliated with Google.
