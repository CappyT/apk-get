// SPDX-License-Identifier: GPL-3.0-or-later

package play

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
)

type rpcResult map[string]map[string]any

func jsonString(s string) string {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	_ = enc.Encode(s)
	return strings.TrimSuffix(buf.String(), "\n")
}

func buildRPC(rpc string, argJSON string, tag string) (string, error) {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode([]any{rpc, argJSON, nil, tag}); err != nil {
		return "", err
	}
	return strings.TrimSuffix(buf.String(), "\n"), nil
}

// batchExecute sends batchexecute RPC entries to play.google.com and parses
// the wrb.fr frames into result[tag][key].
func (c *Client) batchExecute(ctx context.Context, entries []string) (rpcResult, error) {
	encoded := make([]string, 0, len(entries))
	for _, e := range entries {
		encoded = append(encoded, url.QueryEscape(e))
	}
	body := "f.req=[[\n" + strings.Repeat(" ", 16) + strings.Join(encoded, ",") + "\n" + strings.Repeat(" ", 12) + "]]"

	q := url.Values{}
	q.Set("hl", c.Locale.Language)
	q.Set("gl", c.Locale.Country)
	u := webBatchExecuteURL + "?" + q.Encode()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, u, strings.NewReader(body))
	if err != nil {
		return nil, sanitizeTransportError(http.MethodPost, webBatchExecuteURL, err)
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded;charset=utf-8")
	req.Header.Set("Origin", "https://play.google.com")
	resp, err := c.HTTP.Do(req)
	if err != nil {
		return nil, sanitizeTransportError(http.MethodPost, webBatchExecuteURL, err)
	}
	defer resp.Body.Close()
	respBody, err := io.ReadAll(resp.Body)
	if err != nil {
		return nil, sanitizeTransportError(http.MethodPost, webBatchExecuteURL, err)
	}
	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		return nil, errorForStatus(resp.StatusCode, sanitizeErrorBody(respBody))
	}
	return parseRPCFrames(string(respBody))
}

func parseRPCFrames(body string) (rpcResult, error) {
	result := rpcResult{}
	const marker = "wrb.fr"
	const linePrefix = `[["` + marker
	for _, line := range strings.Split(body, "\n") {
		if !strings.HasPrefix(line, linePrefix) {
			continue
		}
		var elements []json.RawMessage
		if err := json.Unmarshal([]byte(line), &elements); err != nil {
			continue
		}
		fromLine := rpcResult{}
		for _, el := range elements {
			var frame []json.RawMessage
			if err := json.Unmarshal(el, &frame); err != nil || len(frame) < 7 {
				continue
			}
			var frameMarker string
			if json.Unmarshal(frame[0], &frameMarker) != nil || frameMarker != marker {
				continue
			}
			var tagAndKey string
			if json.Unmarshal(frame[6], &tagAndKey) != nil {
				continue
			}
			sep := strings.IndexByte(tagAndKey, '@')
			if sep < 0 {
				continue
			}
			tag := tagAndKey[:sep]
			key := tagAndKey[sep+1:]
			var encoded string
			payload := any([]any{})
			if json.Unmarshal(frame[2], &encoded) == nil && encoded != "" && encoded != "null" {
				if err := json.Unmarshal([]byte(encoded), &payload); err != nil {
					return nil, &PlayError{Code: -1, Kind: "malformed response", Reason: "cannot parse batchexecute payload: " + err.Error()}
				}
			}
			if fromLine[tag] == nil {
				fromLine[tag] = map[string]any{}
			}
			fromLine[tag][key] = payload
		}
		for tag, byKey := range fromLine {
			if result[tag] == nil {
				result[tag] = map[string]any{}
			}
			for k, v := range byKey {
				if _, exists := result[tag][k]; !exists {
					result[tag][k] = v
				}
			}
		}
	}
	return result, nil
}

// dig walks JSPB arrays (int keys) and objects (string keys), including the
// sparse trailing {"N": value} form Play uses for high field numbers.
func dig(v any, keys ...any) any {
	cur := v
	for _, k := range keys {
		switch kk := k.(type) {
		case int:
			arr, ok := cur.([]any)
			if !ok {
				return nil
			}
			if len(arr) > 0 {
				if obj, ok := arr[len(arr)-1].(map[string]any); ok && kk >= len(arr)-1 {
					cur = obj[strconv.Itoa(kk+1)]
					continue
				}
			}
			if kk < 0 || kk >= len(arr) {
				return nil
			}
			cur = arr[kk]
		case string:
			obj, ok := cur.(map[string]any)
			if !ok {
				return nil
			}
			cur = obj[kk]
		default:
			return nil
		}
	}
	return cur
}

func digString(v any, keys ...any) string {
	x := dig(v, keys...)
	s, _ := x.(string)
	return s
}

func digDouble(v any, keys ...any) float64 {
	switch x := dig(v, keys...).(type) {
	case float64:
		return x
	case string:
		f, _ := strconv.ParseFloat(x, 64)
		return f
	case json.Number:
		f, _ := x.Float64()
		return f
	}
	return 0
}

func digLong(v any, keys ...any) int64 {
	return int64(digDouble(v, keys...))
}

func digList(v any, keys ...any) []any {
	l, _ := dig(v, keys...).([]any)
	return l
}

func buildSearchRPC(query string) (string, error) {
	arg := `[[[],` + searchToken + `,[` + jsonString(query) + `],4,[null,1],null,null,[]]]`
	return buildRPC("lGYRle", arg, "SearchQueryBuilder@"+query)
}

func buildMetadataRPC(pkg string) (string, error) {
	arg := `[` + metadataToken + `,[[` + jsonString(pkg) + `,7]]]`
	return buildRPC("Ws7gDc", arg, "MetadataBuilder@"+pkg)
}

// Search queries Play's web search (batchexecute) and hydrates the results with
// app metadata. It needs no Google account and works in every region.
func (c *Client) Search(ctx context.Context, query string, limit int) ([]App, error) {
	entry, err := buildSearchRPC(query)
	if err != nil {
		return nil, err
	}
	res, err := c.batchExecute(ctx, []string{entry})
	if err != nil {
		return nil, err
	}
	payload := res["SearchQueryBuilder"][query]
	sections := dig(payload, 0)
	if len(digList(sections)) == 0 {
		return []App{}, nil
	}
	if digString(sections, 0, 1) != "Apps" {
		sections = dig(sections, 1, 0)
	}
	var packages []string
	seen := map[string]bool{}
	for _, entry := range digList(sections, 0, 0) {
		pkg := digString(entry, 12, 0)
		if pkg != "" && !seen[pkg] {
			seen[pkg] = true
			packages = append(packages, pkg)
		}
	}
	if len(packages) == 0 {
		return []App{}, nil
	}
	if limit > 0 && len(packages) > limit {
		packages = packages[:limit]
	}
	meta, err := c.webDetails(ctx, packages)
	if err != nil {
		return nil, err
	}
	apps := make([]App, 0, len(packages))
	for _, pkg := range packages {
		if app, ok := meta[pkg]; ok {
			apps = append(apps, app)
		} else {
			apps = append(apps, App{PackageName: pkg, Source: "web"})
		}
	}
	return apps, nil
}

func (c *Client) webDetails(ctx context.Context, packages []string) (map[string]App, error) {
	out := map[string]App{}
	for start := 0; start < len(packages); start += 20 {
		end := start + 20
		if end > len(packages) {
			end = len(packages)
		}
		chunk := packages[start:end]
		entries := make([]string, 0, len(chunk))
		for _, pkg := range chunk {
			e, err := buildMetadataRPC(pkg)
			if err != nil {
				return nil, err
			}
			entries = append(entries, e)
		}
		res, err := c.batchExecute(ctx, entries)
		if err != nil {
			return nil, err
		}
		for _, pkg := range chunk {
			payload := res["MetadataBuilder"][pkg]
			if app := mapWebApp(pkg, payload); app != nil {
				out[pkg] = *app
			}
		}
	}
	return out, nil
}

func mapWebApp(pkg string, payload any) *App {
	appInfo := dig(payload, 1, 2)
	displayName := digString(appInfo, 0, 0)
	if displayName == "" {
		return nil
	}
	app := &App{
		PackageName:      pkg,
		DisplayName:      displayName,
		DeveloperName:    digString(appInfo, 68, 0),
		DeveloperEmail:   digString(appInfo, 69, 1, 0),
		DeveloperWebsite: digString(appInfo, 69, 0, 5, 2),
		Description:      digString(appInfo, 72, 0, 1),
		ShortDescription: digString(appInfo, 73, 0, 1),
		CategoryName:     digString(appInfo, 79, 0, 0, 2),
		VersionName:      digString(appInfo, 140, 0, 0, 0),
		Installs:         int64(digDouble(appInfo, 13, 2)),
		DownloadString:   digString(appInfo, 13, 3),
		ContainsAds:      digString(appInfo, 48, 0) != "",
		InAppPurchases:   digString(appInfo, 19, 0),
		UpdatedOn:        digString(appInfo, 145, 0, 0),
		ReleasedOn:       digString(appInfo, 10, 0),
		PrivacyPolicyURL: digString(appInfo, 99, 0, 5, 2),
		ShareURL:         digString(appInfo, 41, 0, 2),
		IconURL:          digString(appInfo, 95, 0, 3, 2),
		Source:           "web",
	}
	ratingPayload := dig(appInfo, 51)
	if arr, ok := ratingPayload.([]any); ok && len(arr) > 0 {
		app.Rating = Rating{
			Average:    float32(digDouble(ratingPayload, 0, 1)),
			Label:      digString(ratingPayload, 0, 0),
			CountLabel: digString(ratingPayload, 2, 0),
		}
	}
	offer := dig(appInfo, 57, 0, 0, 0, 0)
	app.IsFree = digDouble(offer, 1, 0, 0) == 0
	app.Price = digString(offer, 1, 0, 2)
	if offer == nil {
		app.IsFree = true
	}

	targetSdk, _ := parseSdkLevels(dig(appInfo, 140, 1))
	if targetSdk > 0 {
		app.TargetSdk = int(targetSdk)
	}

	for _, entry := range digList(appInfo, 71, 0) {
		cert := Certificate{
			SHA1:   digString(entry, 0, 0, 0),
			SHA256: digString(entry, 1, 0, 0),
		}
		if cert.SHA1 != "" || cert.SHA256 != "" {
			app.Certificates = append(app.Certificates, cert)
		}
	}
	return app
}

func parseSdkLevels(payload any) (target, min int64) {
	for _, entry := range []any{dig(payload, 0, 0), dig(payload, 1, 0, 0)} {
		if entry == nil || dig(entry, 0) == nil {
			continue
		}
		sdk := int64(digDouble(entry, 0))
		lbl := digString(entry, 1)
		if lbl == "" {
			if target == 0 {
				target = sdk
			}
		} else if min == 0 {
			min = sdk
		}
	}
	return target, min
}
