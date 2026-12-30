// SPDX-License-Identifier: GPL-3.0-or-later

package play

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	pbv1 "github.com/CappyT/apk-get/internal/play/pb/v1"
	"google.golang.org/protobuf/proto"
)

const (
	URLBase          = "https://android.clients.google.com"
	URLBaseAnonymous = "https://play.googleapis.com"
	URLFDFE          = URLBase + "/fdfe"

	checkinURL             = URLBaseAnonymous + "/checkin"
	checkinAuthURL         = URLBase + "/checkin"
	uploadDeviceConfigURL  = URLBaseAnonymous + "/fdfe/uploadDeviceConfig"
	uploadDeviceConfigAuth = URLBase + "/fdfe/uploadDeviceConfig"
	authURL                = URLBase + "/auth"
	getItemsURL            = URLBaseAnonymous + "/fdfe/getItems"
	deliveryURLAnonymous   = URLBaseAnonymous + "/fdfe/delivery"
	deliveryURLAuth        = URLBase + "/fdfe/delivery"
	acquireURLAuth         = URLBase + "/fdfe/acquire"
	purchaseURLAuth        = URLBase + "/fdfe/purchase"
	searchURLAuth          = URLBase + "/fdfe/search"
	webBatchExecuteURL     = "https://play.google.com/_/PlayStoreUi/data/batchexecute"

	signingCertSHA1 = "38918a453d07199354f8b19af05ec6562ced5788"
	hostAndroid     = "android.clients.google.com"
)

// PlayError is a refusal or HTTP failure from Play.
type PlayError struct {
	Code   int
	Reason string
	Kind   string
}

func (e *PlayError) Error() string {
	return fmt.Sprintf("play error (%s, code %d): %s", e.Kind, e.Code, e.Reason)
}

func errorForStatus(code int, reason string) *PlayError {
	kind := "unknown"
	switch {
	case code == 400:
		kind = "bad request"
	case code == 401:
		kind = "unauthorized"
	case code == 403:
		kind = "forbidden"
	case code == 404:
		kind = "not found"
	case code == 429:
		kind = "rate limited"
	case code >= 500:
		kind = "server error"
	}
	return &PlayError{Code: code, Reason: reason, Kind: kind}
}

// Session is a checked-in device identity, optionally signed into a Google account.
type Session struct {
	Device                  DeviceProfile
	Locale                  Locale
	AdditionalLocales       []Locale
	GsfID                   string
	DeviceConfigToken       string
	CheckinConsistencyToken string
	Email                   string
	AuthToken               string
	AASToken                string
	Authenticated           bool
	dfeCookie               string
	mintedAt                time.Time
	cacheKey                string
	origin                  *Session
}

// Client talks to Google Play using the same flows as Aurora Store's gplayapi.
type Client struct {
	HTTP              *http.Client
	downloadHTTP      *http.Client
	Locale            Locale
	AdditionalLocales []Locale
	Email             string
	AASToken          string
	AuthToken         string

	mu       sync.Mutex
	sessions map[string]*Session
	inflight map[string]*sessionFlight
}

type sessionFlight struct {
	done           chan struct{}
	s              *Session
	err            error
	leaderCanceled bool
}

// Options configures a Client. Empty fields read APK_GET_LOCALE, PLAY_EMAIL,
// PLAY_AAS_TOKEN and PLAY_AUTH_TOKEN from the environment.
type Options struct {
	Locale            string
	Email             string
	AASToken          string
	AuthToken         string
	Timeout           time.Duration
	AdditionalLocales []Locale
}

func NewClient(opts Options) *Client {
	locale := opts.Locale
	if locale == "" {
		locale = os.Getenv("APK_GET_LOCALE")
	}
	email := opts.Email
	if email == "" {
		email = os.Getenv("PLAY_EMAIL")
	}
	aas := opts.AASToken
	if aas == "" {
		aas = os.Getenv("PLAY_AAS_TOKEN")
	}
	auth := opts.AuthToken
	if auth == "" {
		auth = os.Getenv("PLAY_AUTH_TOKEN")
	}
	timeout := opts.Timeout
	if timeout == 0 {
		timeout = 60 * time.Second
	}
	transport := http.DefaultTransport.(*http.Transport).Clone()
	transport.Proxy = http.ProxyFromEnvironment
	cl := &http.Client{Transport: transport, Timeout: timeout}
	downloadClient := &http.Client{Transport: transport}
	return &Client{
		HTTP:              cl,
		downloadHTTP:      downloadClient,
		Locale:            ParseLocale(locale),
		AdditionalLocales: opts.AdditionalLocales,
		Email:             email,
		AASToken:          aas,
		AuthToken:         auth,
		sessions:          map[string]*Session{},
		inflight:          map[string]*sessionFlight{},
	}
}

// WithLocale returns a Client for another locale that shares the HTTP
// transports, account config, AdditionalLocales and timeout, with its own
// session cache.
func (c *Client) WithLocale(locale Locale) *Client {
	return &Client{
		HTTP:              &http.Client{Transport: c.HTTP.Transport, Timeout: c.HTTP.Timeout},
		downloadHTTP:      &http.Client{Transport: c.downloadHTTP.Transport, Timeout: c.downloadHTTP.Timeout},
		Locale:            locale,
		AdditionalLocales: c.AdditionalLocales,
		Email:             c.Email,
		AASToken:          c.AASToken,
		AuthToken:         c.AuthToken,
		sessions:          map[string]*Session{},
		inflight:          map[string]*sessionFlight{},
	}
}

func (c *Client) hasAccount() bool {
	return c.Email != "" && (c.AASToken != "" || c.AuthToken != "")
}

func (c *Client) sessionKey(device DeviceProfile) string {
	key := device.ID + "|" + device.Fingerprint() + "|" + c.Locale.BCP47()
	if c.hasAccount() {
		key += "|auth|" + c.Email
	} else {
		key += "|anon"
	}
	return key
}

func (c *Client) copyCachedSession(s *Session, key string) *Session {
	cp := *s
	cp.AdditionalLocales = c.AdditionalLocales
	cp.origin = s
	cp.cacheKey = key
	return &cp
}

func (c *Client) sessionFor(ctx context.Context, device DeviceProfile) (*Session, error) {
	key := c.sessionKey(device)
	for {
		c.mu.Lock()
		if s, ok := c.sessions[key]; ok && time.Since(s.mintedAt) < 8*time.Hour {
			c.mu.Unlock()
			return c.copyCachedSession(s, key), nil
		}
		if f, ok := c.inflight[key]; ok {
			c.mu.Unlock()
			select {
			case <-f.done:
				if f.leaderCanceled {
					if err := ctx.Err(); err != nil {
						return nil, err
					}
					// The leader's own context ended; become a leader or wait on a new flight.
					continue
				}
				if f.err != nil {
					return nil, f.err
				}
				return c.copyCachedSession(f.s, key), nil
			case <-ctx.Done():
				return nil, ctx.Err()
			}
		}
		if c.inflight == nil {
			c.inflight = map[string]*sessionFlight{}
		}
		f := &sessionFlight{done: make(chan struct{})}
		c.inflight[key] = f
		c.mu.Unlock()

		var (
			s   *Session
			err error
		)
		if c.hasAccount() {
			s, err = c.mintAuthenticated(ctx, device)
		} else {
			s, err = c.mintAnonymous(ctx, device)
		}
		leaderCanceled := err != nil && ctx.Err() != nil
		if err == nil {
			s.mintedAt = time.Now()
			s.AdditionalLocales = c.AdditionalLocales
			s.cacheKey = key
		}

		c.mu.Lock()
		if err == nil {
			if c.sessions == nil {
				c.sessions = map[string]*Session{}
			}
			c.sessions[key] = s
		}
		delete(c.inflight, key)
		f.s, f.err, f.leaderCanceled = s, err, leaderCanceled
		close(f.done)
		c.mu.Unlock()
		if err != nil {
			return nil, err
		}
		return c.copyCachedSession(s, key), nil
	}
}

func (c *Client) invalidateSession(s *Session) {
	if s == nil {
		return
	}
	origin := s.origin
	if origin == nil {
		origin = s
	}
	key := s.cacheKey
	if key == "" {
		return
	}
	c.mu.Lock()
	if c.sessions[key] == origin {
		delete(c.sessions, key)
	}
	c.mu.Unlock()
}

func isAuthPlayError(err error) bool {
	var pe *PlayError
	return errors.As(err, &pe) && (pe.Code == http.StatusUnauthorized || pe.Code == http.StatusForbidden)
}

// sanitizeTransportError unwraps *url.Error so query tokens and signed URLs
// never reach callers. It keeps the method, scheme/host/path and cause.
func sanitizeTransportError(method, rawURL string, err error) error {
	safe := method + " request"
	if u, perr := url.Parse(rawURL); perr == nil && u.Scheme != "" && u.Host != "" {
		safe = method + " " + (&url.URL{Scheme: u.Scheme, Host: u.Host, Path: u.Path}).String()
	}
	for {
		var ue *url.Error
		if !errors.As(err, &ue) {
			break
		}
		if ue.Err == nil {
			err = errors.New("request failed")
			break
		}
		err = ue.Err
	}
	return fmt.Errorf("%s failed: %w", safe, err)
}

func splitComma(s string) []string {
	return strings.Split(s, ",")
}

func buildDeviceConfig(d DeviceProfile) *pbv1.DeviceConfigurationProto {
	features := splitComma(d.Property("Features"))
	deviceFeatures := make([]*pbv1.DeviceFeature, 0, len(features))
	for _, f := range features {
		deviceFeatures = append(deviceFeatures, &pbv1.DeviceFeature{
			Name:  proto.String(f),
			Value: proto.Int32(0),
		})
	}
	lowRAM := d.Int("LowRamDevice")
	maxCores := d.Int("MaxNumOfCPUCores")
	if maxCores == 0 {
		maxCores = 8
	}
	totalMem := d.Int64("TotalMemoryBytes")
	if totalMem == 0 {
		totalMem = 8589935000
	}
	return &pbv1.DeviceConfigurationProto{
		TouchScreen:            proto.Int32(int32(d.Int("TouchScreen"))),
		Keyboard:               proto.Int32(int32(d.Int("Keyboard"))),
		Navigation:             proto.Int32(int32(d.Int("Navigation"))),
		ScreenLayout:           proto.Int32(int32(d.Int("ScreenLayout"))),
		HasHardKeyboard:        proto.Bool(d.Property("HasHardKeyboard") == "true"),
		HasFiveWayNavigation:   proto.Bool(d.Property("HasFiveWayNavigation") == "true"),
		LowRamDevice:           proto.Int32(int32(lowRAM)),
		MaxNumOf_CPUCores:      proto.Int32(int32(maxCores)),
		TotalMemoryBytes:       proto.Int64(totalMem),
		DeviceClass:            proto.Int32(0),
		ScreenDensity:          proto.Int32(int32(d.Int("Screen.Density"))),
		ScreenWidth:            proto.Int32(int32(d.Int("Screen.Width"))),
		ScreenHeight:           proto.Int32(int32(d.Int("Screen.Height"))),
		NativePlatform:         d.Platforms,
		SystemSharedLibrary:    splitComma(d.Property("SharedLibraries")),
		SystemAvailableFeature: splitComma(d.Property("Features")),
		SystemSupportedLocale:  splitComma(d.Property("Locales")),
		GlEsVersion:            proto.Int32(int32(d.Int("GL.Version"))),
		GlExtension:            splitComma(d.Property("GL.Extensions")),
		DeviceFeature:          deviceFeatures,
	}
}

func buildCheckinRequest(d DeviceProfile, locale Locale) *pbv1.AndroidCheckinRequest {
	now := time.Now().Unix()
	build := &pbv1.AndroidBuildProto{
		Id:             proto.String(d.Property("Build.FINGERPRINT")),
		Product:        proto.String(d.Property("Build.HARDWARE")),
		Carrier:        proto.String(d.Property("Build.BRAND")),
		Radio:          proto.String(d.Property("Build.RADIO")),
		Bootloader:     proto.String(d.Property("Build.BOOTLOADER")),
		Device:         proto.String(d.Property("Build.DEVICE")),
		SdkVersion:     proto.Int32(int32(d.Int("Build.VERSION.SDK_INT"))),
		Model:          proto.String(d.Property("Build.MODEL")),
		Manufacturer:   proto.String(d.Property("Build.MANUFACTURER")),
		BuildProduct:   proto.String(d.Property("Build.PRODUCT")),
		Client:         proto.String(d.Property("Client")),
		OtaInstalled:   proto.Bool(d.Property("OtaInstalled") == "true"),
		Timestamp:      proto.Int64(now),
		GoogleServices: proto.Int32(int32(d.Int("GSF.version"))),
	}
	checkin := &pbv1.AndroidCheckinProto{
		Build:           build,
		LastCheckinMsec: proto.Int64(0),
		CellOperator:    proto.String(d.Property("CellOperator")),
		SimOperator:     proto.String(d.Property("SimOperator")),
		Roaming:         proto.String(d.Property("Roaming")),
		UserNumber:      proto.Int32(0),
	}
	return &pbv1.AndroidCheckinRequest{
		Id:                  proto.Int64(0),
		Checkin:             checkin,
		Locale:              proto.String(locale.JavaString()),
		TimeZone:            proto.String(d.Property("TimeZone")),
		Version:             proto.Int32(3),
		DeviceConfiguration: buildDeviceConfig(d),
		Fragment:            proto.Int32(0),
	}
}

func (c *Client) do(ctx context.Context, method, rawURL string, query url.Values, headers map[string]string, body []byte, contentType, hostOverride string) ([]byte, int, error) {
	u := rawURL
	if len(query) > 0 {
		u += "?" + query.Encode()
	}
	var rdr io.Reader
	if body != nil {
		rdr = bytes.NewReader(body)
	}
	req, err := http.NewRequestWithContext(ctx, method, u, rdr)
	if err != nil {
		return nil, 0, sanitizeTransportError(method, rawURL, err)
	}
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	if contentType != "" {
		req.Header.Set("Content-Type", contentType)
	}
	if hostOverride != "" {
		req.Host = hostOverride
	}
	resp, err := c.HTTP.Do(req)
	if err != nil {
		return nil, 0, sanitizeTransportError(method, rawURL, err)
	}
	defer resp.Body.Close()
	respBody, err := io.ReadAll(resp.Body)
	if err != nil {
		return nil, resp.StatusCode, sanitizeTransportError(method, rawURL, err)
	}
	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		reason := decodePlayError(respBody, resp.Status, resp.Header.Get("Content-Type"))
		return respBody, resp.StatusCode, errorForStatus(resp.StatusCode, reason)
	}
	return respBody, resp.StatusCode, nil
}

var (
	urlQueryValueRe = regexp.MustCompile(`([?&][A-Za-z0-9_.~-]+=)[^&\s"'<>]+`)
	bearerTokenRe   = regexp.MustCompile(`(?i)\bBearer\s+[A-Za-z0-9._~+/=-]+`)
)

// sanitizeErrorBody bounds error text and redacts query values (signed download
// tokens, auth tokens) and bearer values that a proxy or upstream may echo.
func sanitizeErrorBody(body []byte) string {
	text := strings.TrimSpace(string(body))
	if len(text) > 300 {
		text = text[:300]
	}
	text = urlQueryValueRe.ReplaceAllString(text, "${1}REDACTED")
	text = bearerTokenRe.ReplaceAllString(text, "Bearer REDACTED")
	return text
}

func decodePlayError(body []byte, status, contentType string) string {
	ct := strings.ToLower(strings.Split(contentType, ";")[0])
	if strings.TrimSpace(ct) == "application/x-protobuf" || strings.TrimSpace(ct) == "application/protobuf" || strings.TrimSpace(ct) == "application/x-protobuffer" {
		var sr pbv1.ServerResponse
		if err := proto.Unmarshal(body, &sr); err == nil && sr.GetError().GetMessage() != "" {
			return sanitizeErrorBody([]byte(sr.GetError().GetMessage()))
		}
	}
	text := sanitizeErrorBody(body)
	if text == "" {
		text = status
	}
	return text
}

func (c *Client) checkin(ctx context.Context, device DeviceProfile, locale Locale, anonymous bool) (gsfID, consistency string, err error) {
	reqBytes, err := proto.Marshal(buildCheckinRequest(device, locale))
	if err != nil {
		return "", "", err
	}
	urlStr := checkinAuthURL
	headers := authHeaders(device, "")
	ua := userAgentAuth(device)
	if anonymous {
		urlStr = checkinURL
		ua = userAgentPlay(device)
	}
	headers["User-Agent"] = ua
	body, _, err := c.do(ctx, http.MethodPost, urlStr, nil, headers, reqBytes, "application/x-protobuffer", hostAndroid)
	if err != nil {
		return "", "", err
	}
	var resp pbv1.AndroidCheckinResponse
	if err := proto.Unmarshal(body, &resp); err != nil {
		return "", "", &PlayError{Code: -1, Kind: "malformed response", Reason: "cannot parse checkin response: " + err.Error()}
	}
	return strconv.FormatUint(resp.GetAndroidId(), 16), resp.GetDeviceCheckinConsistencyToken(), nil
}

func (c *Client) uploadDeviceConfig(ctx context.Context, s *Session, anonymous bool) (string, error) {
	reqBytes, err := proto.Marshal(&pbv1.UploadDeviceConfigRequest{
		DeviceConfiguration: buildDeviceConfig(s.Device),
	})
	if err != nil {
		return "", err
	}
	urlStr := uploadDeviceConfigAuth
	if anonymous {
		urlStr = uploadDeviceConfigURL
	}
	body, _, err := c.do(ctx, http.MethodPost, urlStr, nil, dfeHeaders(s), reqBytes, "application/x-protobuf", hostAndroid)
	if err != nil {
		return "", err
	}
	var resp pbv1.ResponseWrapper
	if err := proto.Unmarshal(body, &resp); err != nil {
		return "", &PlayError{Code: -1, Kind: "malformed response", Reason: "cannot parse uploadDeviceConfig response: " + err.Error()}
	}
	token := resp.GetPayload().GetUploadDeviceConfigResponse().GetUploadDeviceConfigToken()
	if token == "" {
		return "", &PlayError{Code: -1, Kind: "malformed response", Reason: "uploadDeviceConfig returned an empty token"}
	}
	return token, nil
}

func (c *Client) mintAnonymous(ctx context.Context, device DeviceProfile) (*Session, error) {
	gsfID, consistency, err := c.checkin(ctx, device, c.Locale, true)
	if err != nil {
		return nil, err
	}
	s := &Session{
		Device:                  device,
		Locale:                  c.Locale,
		GsfID:                   gsfID,
		CheckinConsistencyToken: consistency,
	}
	token, err := c.uploadDeviceConfig(ctx, s, true)
	if err != nil {
		return nil, err
	}
	s.DeviceConfigToken = token
	return s, nil
}

func (c *Client) authTokenFromAAS(ctx context.Context, s *Session) (string, error) {
	params := url.Values{}
	add := func(k, v string) { params.Set(k, v) }
	add("androidId", s.GsfID)
	add("sdk_version", s.Device.Property("Build.VERSION.SDK_INT"))
	add("Email", s.Email)
	add("google_play_services_version", s.Device.Property("GSF.version"))
	add("device_country", s.Locale.CountryLower())
	add("lang", s.Locale.LanguageLower())
	add("callerSig", signingCertSHA1)

	add("app", "com.android.vending")
	add("client_sig", signingCertSHA1)
	add("callerPkg", "com.google.android.gms")
	add("Token", s.AASToken)
	add("oauth2_foreground", "1")
	add("token_request_options", "CAA4AVAB")
	add("check_email", "1")
	add("system_partition", "1")
	add("droidguard_results", "null")
	add("service", "oauth2:https://www.googleapis.com/auth/googleplay")

	headers := authHeaders(s.Device, s.GsfID)
	headers["app"] = "com.google.android.gms"
	body, _, err := c.do(ctx, http.MethodPost, authURL, params, headers, nil, "", "")
	if err != nil {
		return "", err
	}
	values := map[string]string{}
	for _, line := range strings.Split(string(body), "\n") {
		line = strings.TrimRight(line, "\r")
		idx := strings.IndexByte(line, '=')
		if idx <= 0 {
			continue
		}
		values[strings.TrimSpace(line[:idx])] = strings.TrimSpace(line[idx+1:])
	}
	token := values["Auth"]
	if token == "" {
		return "", &PlayError{Code: 401, Kind: "unauthorized", Reason: "could not mint Google Play token from AAS token"}
	}
	return token, nil
}

func (c *Client) mintAuthenticated(ctx context.Context, device DeviceProfile) (*Session, error) {
	gsfID, consistency, err := c.checkin(ctx, device, c.Locale, false)
	if err != nil {
		return nil, err
	}
	s := &Session{
		Device:                  device,
		Locale:                  c.Locale,
		GsfID:                   gsfID,
		Email:                   c.Email,
		AASToken:                c.AASToken,
		CheckinConsistencyToken: consistency,
		Authenticated:           true,
	}
	if c.AuthToken != "" {
		s.AuthToken = c.AuthToken
	}
	token, err := c.uploadDeviceConfig(ctx, s, false)
	if err != nil {
		return nil, err
	}
	s.DeviceConfigToken = token
	if c.AASToken != "" && c.AuthToken == "" {
		playToken, err := c.authTokenFromAAS(ctx, s)
		if err != nil {
			return nil, err
		}
		s.AuthToken = playToken
	}
	return s, nil
}

// MarshalJSON renders sessions without secrets for debugging.
func (s *Session) MarshalJSON() ([]byte, error) {
	type view struct {
		GsfID         string `json:"gsfId"`
		Device        string `json:"device"`
		Locale        string `json:"locale"`
		Authenticated bool   `json:"authenticated"`
	}
	return json.Marshal(view{GsfID: s.GsfID, Device: s.Device.ID, Locale: s.Locale.BCP47(), Authenticated: s.Authenticated})
}
