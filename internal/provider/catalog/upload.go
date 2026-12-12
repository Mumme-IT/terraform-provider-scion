package catalog

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"time"

	"github.com/Mumme-IT/scion-terraform-provider/internal/hub"
	"github.com/Mumme-IT/scion-terraform-provider/internal/signedupload"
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
	remote  *signedupload.Target // Nil for an independently constructed Hub staging route.
	expires time.Time
}

var objectStorageClient = signedupload.NewClient(nil)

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
		return catalogItem{}, fmt.Errorf("request catalog upload: %w", catalogHubFailure(response, err))
	}
	targets, err := receipt.targets(api.client.Endpoint(), collection, id, baseline, files)
	if err != nil {
		return catalogItem{}, fmt.Errorf("%w (%s)", err, hubStatus(response))
	}
	sources := fields.sources()
	for i, file := range files {
		target := targets[file.Path]
		body, err := stagedBytes(file, sources[file.Path])
		if err != nil {
			return catalogItem{}, fmt.Errorf("cannot verify bytes for catalog file %d; plan again", i+1)
		}
		if !time.Now().Before(target.expires) {
			return catalogItem{}, fmt.Errorf("%w (%s)", errCatalogUploadExpired, hubStatus(response))
		}
		if target.remote == nil {
			route := append([]string{collection, id.object, "files"}, strings.Split(file.Path, "/")...)
			stage, err := api.client.PutFile(ctx, route, url.Values{"uploadId": {receipt.ID}}, body)
			if err != nil || stage.StatusCode != http.StatusOK {
				return catalogItem{}, fmt.Errorf("stage catalog file on the Hub: %w", catalogHubFailure(stage, err))
			}
		} else {
			status, err := objectStorageClient.Put(ctx, target.remote, body)
			if err != nil {
				return catalogItem{}, fmt.Errorf("stage catalog file in object storage: %w (%s)", err, hubStatus(response))
			}
			if status != http.StatusOK {
				return catalogItem{}, fmt.Errorf("object storage rejected catalog staging (HTTP %d; upload receipt %s)", status, hubStatus(response))
			}
		}
	}
	current, readback, err := api.readItem(ctx, id)
	if err != nil {
		return catalogItem{}, fmt.Errorf("cannot verify the scoped catalog entry before finalizing: %w", err)
	}
	if current.ContentHash != baseline.ContentHash || current.Status != baseline.Status ||
		!slices.Equal(current.Files, baseline.Files) || current.metadataFields != baseline.metadataFields ||
		current.StorageBucket != baseline.StorageBucket || current.StoragePath != baseline.StoragePath || current.Layout != baseline.Layout {
		return catalogItem{}, fmt.Errorf("Hub catalog entry changed during staging (%s); refresh and plan again", hubStatus(readback))
	}
	return api.finalize(ctx, id, receipt.ID, baseline.ContentHash, files)
}

var (
	errInvalidCatalogTarget = errors.New("Hub returned an invalid catalog upload target")
	errCatalogUploadExpired = errors.New("catalog upload URL expired; plan and apply again")
)

func (receipt uploadReceipt) targets(endpoint, collection string, id catalogID, item catalogItem, files []manifestFile) (map[string]stageTarget, error) {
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
	contentBase := item.stagingBase(collection, id)
	var local bool
	for _, row := range receipt.URLs {
		if !wanted[row.Path] || row.Method != http.MethodPut {
			return nil, errors.New("Hub returned an unexpected catalog upload target")
		}
		delete(wanted, row.Path)
		if !time.Now().Before(row.Expires) {
			return nil, errCatalogUploadExpired
		}
		target, err := row.target(base, collection, id.object, receipt.ID, item.StorageBucket, contentBase)
		if err != nil {
			return nil, err
		}
		if len(targets) > 0 && local != (target.remote == nil) {
			return nil, errors.New("Hub returned a mix of local and signed catalog upload targets")
		}
		local = target.remote == nil
		targets[row.Path] = target
	}
	return targets, nil
}

func (item catalogItem) stagingBase(collection string, id catalogID) string {
	scopePrefix := collection + "/global/"
	switch id.scope.kind {
	case "project":
		scopePrefix = collection + "/groves/" + id.scope.id + "/"
	case "user":
		scopePrefix = collection + "/users/" + id.scope.id + "/"
	}
	namespace := ""
	storagePath := item.StoragePath
	if tail, namespaced := strings.CutPrefix(storagePath, "hubs/"); namespaced {
		hubID, suffix, ok := strings.Cut(tail, "/")
		if !ok || hubID == "" || hubID == "." || hubID == ".." {
			return ""
		}
		namespace, storagePath = "hubs/"+hubID+"/", suffix
	}
	// Blob rows keep the stored path even after a slug change. The pinned Hub
	// derives the migration path for legacy rows using the current slug.
	// We can only accept the namespace reported by the verified catalog item.
	switch item.Layout {
	case "blobs":
		slug, scoped := strings.CutPrefix(storagePath, scopePrefix)
		slug, rowID := strings.CutSuffix(slug, "."+id.object)
		if scoped && rowID && slugPattern.MatchString(slug) {
			return item.StoragePath
		}
	case "":
		if strings.HasPrefix(storagePath, scopePrefix) && slugPattern.MatchString(item.Slug) {
			return namespace + scopePrefix + item.Slug + "." + id.object
		}
	}
	return ""
}

func (row uploadURL) target(base *url.URL, collection, objectID, uploadID, bucket, contentBase string) (stageTarget, error) {
	relative := "/" + collection + "/" + objectID + "/files/" + row.Path
	stagingQuery := "uploadId=" + uploadID
	// The pinned Hub interpolates the logical path in the local URL without
	// escaping it. Match that literal form before parsing reserved characters.
	// A TLS-terminating proxy can cause an HTTP receipt. PutFile still uses the configured HTTPS endpoint.
	literal := base.Host + "/api/v1" + relative + "?" + stagingQuery
	local := row.URL == "https://"+literal || row.URL == "http://"+literal
	if !local {
		parsed, err := url.Parse(row.URL)
		local = err == nil && (parsed.Scheme == "https" || parsed.Scheme == "http") && parsed.User == nil && !strings.Contains(row.URL, "#") &&
			sameOrigin(parsed, base) && (parsed.Path == "/api/v1"+relative || parsed.Path == base.Path+relative) &&
			parsed.RawQuery == stagingQuery && !strings.Contains(strings.ToLower(parsed.EscapedPath()), "%2f")
	}
	if local {
		if !signedupload.LocalHeaders(row.Headers) {
			return stageTarget{}, errInvalidCatalogTarget
		}
		if strings.HasPrefix(row.Path, "..") || strings.Contains(row.Path, "/..") {
			return stageTarget{}, errors.New("Hub local staging rejects a file path component starting with two dots")
		}
		return stageTarget{expires: row.Expires}, nil
	}
	if contentBase == "" {
		return stageTarget{}, errInvalidCatalogTarget
	}
	object := contentBase + ".staging/" + uploadID + "/" + row.Path
	target, err := signedupload.Validate(row.URL, bucket, object, row.Headers, row.Expires)
	if errors.Is(err, signedupload.ErrExpired) {
		return stageTarget{}, errCatalogUploadExpired
	}
	if err != nil {
		return stageTarget{}, errInvalidCatalogTarget
	}
	return stageTarget{remote: target, expires: row.Expires}, nil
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
	writeErr := err
	if err != nil || response.StatusCode != http.StatusOK {
		writeErr = catalogHubFailure(response, err)
	}
	if response.StatusCode >= 300 && response.StatusCode < 500 {
		var failure *hub.APIError
		if response.StatusCode == http.StatusConflict && errors.As(writeErr, &failure) && failure.Code == conflict {
			return catalogItem{}, fmt.Errorf("Hub rejected catalog finalization: %w; refresh and plan again", writeErr)
		}
		if response.StatusCode == http.StatusBadRequest {
			return catalogItem{}, fmt.Errorf("Hub rejected the catalog manifest or staged file hashes: %w; plan and apply again", writeErr)
		}
		return catalogItem{}, fmt.Errorf("finalize catalog upload: %w", writeErr)
	}
	if err == nil && response.StatusCode == http.StatusOK {
		if result.validate(api.kind, id.scope, id.object) != nil || !result.publishedManifest(files) {
			return catalogItem{}, fmt.Errorf("Hub finalization reply does not match the scoped active catalog manifest (%s)", hubStatus(response))
		}
	}
	// Also reconcile ambiguous responses via the verified item. Never send
	// another finalize POST or start a fresh upload on this code path.
	item, readback, readErr := api.readItem(ctx, id)
	if readErr == nil && item.publishedManifest(files) {
		return item, nil
	}
	if readErr == nil {
		readErr = fmt.Errorf("readback did not match the published manifest (%s)", hubStatus(readback))
	}
	if writeErr != nil {
		readErr = fmt.Errorf("finalize catalog upload: %w; readback: %w", writeErr, readErr)
	}
	return catalogItem{}, fmt.Errorf("cannot verify the scoped active catalog manifest after finalization: %w; refresh and plan again", readErr)
}

func catalogHubFailure(response hub.Response, err error) error {
	var failure *hub.APIError
	if errors.As(err, &failure) {
		return failure
	}
	if response.StatusCode == 0 {
		return signedupload.TransportCause(err)
	}
	if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return fmt.Errorf("Hub response (%s): %w", hubStatus(response), signedupload.TransportCause(err))
	}
	return fmt.Errorf("unexpected Hub response (%s)", hubStatus(response))
}

func hubStatus(response hub.Response) string {
	status := fmt.Sprintf("HTTP %d", response.StatusCode)
	if response.RequestID != "" {
		status += "; request ID " + response.RequestID
	}
	return status
}
