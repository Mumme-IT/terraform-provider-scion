package catalog

import (
	"bytes"
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"path"
	"slices"
	"strings"
	"time"

	"github.com/Mumme-IT/scion-terraform-provider/internal/hub"
)

type uploadFile struct {
	Path string `json:"path"`
	Size int64  `json:"size"`
}

type uploadReceipt struct {
	ID   string      `json:"uploadId"`
	URLs []uploadURL `json:"uploadUrls"`
}

type uploadURL struct {
	Path    string            `json:"path"`
	URL     string            `json:"url"`
	Method  string            `json:"method"`
	Headers map[string]string `json:"headers"`
	Expires time.Time         `json:"expires"`
}

type stageTarget struct {
	remote  *url.URL // Nil for an independently constructed Hub staging route.
	headers http.Header
	expires time.Time
}

// This client has no Hub transport, proxy, cookies, client certificate, or
// redirect behavior. The URL itself authorizes exactly one storage request.
var objectStorageClient = &http.Client{
	Transport: &http.Transport{
		TLSClientConfig:    &tls.Config{MinVersion: tls.VersionTLS12},
		DisableCompression: true,
	},
	Timeout:       30 * time.Second,
	CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
}

func (api catalogAPI) publish(ctx context.Context, id catalogID, baseline catalogItem, files []manifestFile, fields contentFields) (catalogItem, error) {
	collection := api.kind.collection()
	var upload struct {
		Files []uploadFile `json:"files"`
	}
	for _, file := range files {
		upload.Files = append(upload.Files, uploadFile{file.Path, file.Size})
	}
	var receipt uploadReceipt
	response, err := api.client.Do(ctx, hub.Request{
		Method: http.MethodPost, Segments: []string{collection, id.object, "upload"}, Body: upload,
	}, &receipt)
	if err != nil || response.StatusCode != http.StatusOK {
		return catalogItem{}, transferFailure("request catalog upload", response.StatusCode)
	}
	targets, err := receipt.targets(api.client.Endpoint(), collection, id.object, files)
	if err != nil {
		return catalogItem{}, err
	}
	sources := fields.sources()
	for _, file := range files {
		target := targets[file.Path]
		body, err := stagedBytes(file, sources[file.Path])
		if err != nil {
			return catalogItem{}, err
		}
		if !time.Now().Before(target.expires) {
			return catalogItem{}, errors.New("catalog upload URL expired; plan and apply again")
		}
		if target.remote == nil {
			err = api.client.PutCatalogStage(ctx, collection, id.object, receipt.ID, file.Path, body)
		} else {
			err = target.put(ctx, body)
		}
		if err != nil {
			return catalogItem{}, err
		}
	}
	current, err := api.read(ctx, id)
	if err != nil {
		return catalogItem{}, errors.New("cannot verify the scoped catalog entry before finalizing")
	}
	if current.ContentHash != baseline.ContentHash || current.Status != baseline.Status ||
		!slices.Equal(current.Files, baseline.Files) || current.metadataFields != baseline.metadataFields {
		return catalogItem{}, errors.New("Hub catalog entry changed during staging; refresh and plan again")
	}
	return api.finalize(ctx, id, receipt.ID, baseline.ContentHash, files)
}

func (receipt uploadReceipt) targets(endpoint, collection, objectID string, files []manifestFile) (map[string]stageTarget, error) {
	if !uuidPattern.MatchString(receipt.ID) || len(receipt.URLs) != len(files) {
		return nil, errors.New("Hub returned an incomplete catalog upload receipt")
	}
	base, err := url.Parse(endpoint)
	if err != nil {
		return nil, errors.New("cannot verify the configured Hub origin")
	}
	wanted := make(map[string]bool, len(files))
	for _, file := range files {
		wanted[file.Path] = true
	}
	targets := make(map[string]stageTarget, len(files))
	for _, row := range receipt.URLs {
		if !wanted[row.Path] || row.Method != http.MethodPut {
			return nil, errors.New("Hub returned an unexpected catalog upload target")
		}
		delete(wanted, row.Path)
		if !time.Now().Before(row.Expires) {
			return nil, errors.New("catalog upload URL expired; plan and apply again")
		}
		target, err := row.target(base, collection, objectID, receipt.ID)
		if err != nil {
			return nil, err
		}
		targets[row.Path] = target
	}
	return targets, nil
}

func (row uploadURL) target(base *url.URL, collection, objectID, uploadID string) (stageTarget, error) {
	invalid := errors.New("Hub returned an invalid catalog upload target")
	relative := "/" + collection + "/" + objectID + "/files/" + row.Path
	stagingQuery := "uploadId=" + uploadID
	// The pinned Hub interpolates the logical path in the local URL without
	// escaping it. Match that literal form before parsing reserved characters.
	local := row.URL == "https://"+base.Host+"/api/v1"+relative+"?"+stagingQuery
	var target *url.URL
	if !local {
		parsed, err := url.Parse(row.URL)
		if err != nil || parsed.Scheme != "https" || parsed.Hostname() == "" || parsed.Opaque != "" ||
			parsed.User != nil || strings.Contains(row.URL, "#") {
			return stageTarget{}, invalid
		}
		if sameOrigin(parsed, base) {
			if (parsed.Path != "/api/v1"+relative && parsed.Path != base.Path+relative) ||
				parsed.RawQuery != stagingQuery {
				return stageTarget{}, invalid
			}
			local = true
		} else {
			if path.Clean(parsed.Path) != parsed.Path ||
				!strings.HasSuffix(parsed.Path, "."+objectID+".staging/"+uploadID+"/"+row.Path) {
				return stageTarget{}, invalid
			}
			target = parsed
		}
	}
	headers := make(http.Header, len(row.Headers))
	for name, value := range row.Headers {
		name = http.CanonicalHeaderKey(name)
		if headers.Get(name) != "" || strings.TrimSpace(value) != value || value == "" ||
			strings.ContainsAny(value, "\r\n\x00") {
			return stageTarget{}, invalid
		}
		switch name {
		case "Content-Type":
			if local && value != "application/octet-stream" {
				return stageTarget{}, invalid
			}
		case "X-Goog-Content-Length-Range", "X-Goog-If-Generation-Match":
			if local {
				return stageTarget{}, invalid
			}
		default:
			return stageTarget{}, invalid
		}
		headers.Set(name, value)
	}
	if target != nil && !signedStorageQuery(target.RawQuery, headers) {
		return stageTarget{}, invalid
	}
	if local && (strings.HasPrefix(row.Path, "..") || strings.Contains(row.Path, "/..")) {
		return stageTarget{}, errors.New("Hub local staging rejects a file path component starting with two dots")
	}
	return stageTarget{target, headers, row.Expires}, nil
}

func sameOrigin(a, b *url.URL) bool {
	port := func(u *url.URL) string {
		if u.Port() == "" {
			return "443"
		}
		return u.Port()
	}
	return strings.EqualFold(a.Hostname(), b.Hostname()) && port(a) == port(b)
}

func signedStorageQuery(raw string, headers http.Header) bool {
	query, err := url.ParseQuery(raw)
	if err != nil || query.Get("X-Goog-Algorithm") != "GOOG4-RSA-SHA256" {
		return false
	}
	for _, key := range []string{
		"X-Goog-Algorithm", "X-Goog-Credential", "X-Goog-Date", "X-Goog-Expires", "X-Goog-SignedHeaders", "X-Goog-Signature",
	} {
		if len(query[key]) != 1 || query.Get(key) == "" {
			return false
		}
	}
	signed := []string{"host"}
	for name := range headers {
		signed = append(signed, strings.ToLower(name))
	}
	slices.Sort(signed)
	return len(query) == 6 && query.Get("X-Goog-SignedHeaders") == strings.Join(signed, ";")
}

func (target stageTarget) put(ctx context.Context, body []byte) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodPut, target.remote.String(), bytes.NewReader(body))
	if err != nil {
		return errors.New("cannot construct object storage staging request")
	}
	req.GetBody = nil
	req.Header = target.headers
	resp, err := objectStorageClient.Do(req)
	if err != nil {
		return errors.New("object storage staging HTTPS request failed")
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("object storage rejected catalog staging (HTTP %d)", resp.StatusCode)
	}
	return nil
}

type finalizeUpload struct {
	UploadID string          `json:"uploadId"`
	Manifest contentManifest `json:"manifest"`
}

type contentManifest struct {
	Version string         `json:"version"`
	Files   []manifestFile `json:"files"`
}

func (api catalogAPI) finalize(ctx context.Context, id catalogID, uploadID, expectedHash string, files []manifestFile) (catalogItem, error) {
	common := finalizeUpload{uploadID, contentManifest{"1.0", files}}
	var body any = common
	conflict := "harness_config_conflict"
	if api.kind == templateKind {
		body = struct {
			finalizeUpload
			ExpectedHash string `json:"expectedContentHash"`
		}{common, expectedHash}
		conflict = "template_conflict"
	}
	var result catalogItem
	response, err := api.client.Do(ctx, hub.Request{
		Method: http.MethodPost, Segments: []string{api.kind.collection(), id.object, "finalize"}, Body: body,
	}, &result)
	if response.StatusCode >= 300 && response.StatusCode < 500 {
		var failure *hub.APIError
		if response.StatusCode == http.StatusConflict && errors.As(err, &failure) && failure.Code == conflict {
			return catalogItem{}, fmt.Errorf("Hub rejected catalog finalization (HTTP 409, %s); refresh and plan again", conflict)
		}
		if response.StatusCode == http.StatusBadRequest {
			return catalogItem{}, errors.New("Hub rejected the catalog manifest or staged file hashes (HTTP 400); plan and apply again")
		}
		return catalogItem{}, transferFailure("finalize catalog upload", response.StatusCode)
	}
	if err == nil && response.StatusCode == http.StatusOK {
		if result.validate(api.kind, id.scope, id.object) != nil || !result.publishedManifest(files) {
			return catalogItem{}, errors.New("Hub finalization reply does not match the scoped active catalog manifest")
		}
	}
	// Also reconcile ambiguous responses via the verified item. Never send
	// another finalize POST or start a fresh upload on this code path.
	item, readErr := api.read(ctx, id)
	if readErr != nil || !item.publishedManifest(files) {
		return catalogItem{}, errors.New("cannot verify the scoped active catalog manifest after finalization; refresh and plan again")
	}
	return item, nil
}

func transferFailure(operation string, status int) error {
	if status == 0 {
		return fmt.Errorf("unable to %s over HTTPS", operation)
	}
	return fmt.Errorf("unable to %s (HTTP %d)", operation, status)
}
