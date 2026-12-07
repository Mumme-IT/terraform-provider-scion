package skills

import (
	"bytes"
	"context"
	"crypto/sha256"
	"crypto/tls"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"slices"
	"strings"
	"time"

	"github.com/Mumme-IT/scion-terraform-provider/internal/hub"
)

const (
	maxFileBytes  = 10 << 20
	maxTotalBytes = 50 << 20
)

type publishFileInput struct {
	Path   string `tfsdk:"path"`
	Source string `tfsdk:"source"`
	SHA256 string `tfsdk:"sha256"`
	Mode   string `tfsdk:"mode"`
}

func prepareFiles(inputs []publishFileInput) ([]manifestFile, map[string][]byte, error) {
	if len(inputs) == 0 || len(inputs) > 50 {
		return nil, nil, errors.New("publication requires 1 to 50 files")
	}
	files := make([]manifestFile, len(inputs))
	sources := make(map[string]string, len(inputs))
	for i, input := range inputs {
		if !hash256.MatchString(input.SHA256) || (input.Mode != "" && input.Mode != "0644" && input.Mode != "0755") {
			return nil, nil, fmt.Errorf("file %d requires a sha256: digest and mode 0644 or 0755", i+1)
		}
		files[i] = manifestFile{Path: input.Path, Hash: input.SHA256, Mode: input.Mode}
		sources[input.Path] = input.Source
	}
	if err := validateManifest(files); err != nil {
		return nil, nil, err
	}
	if _, ok := sources["SKILL.md"]; !ok {
		return nil, nil, errors.New("the manifest requires SKILL.md at its root")
	}
	total := 0
	payloads := make(map[string][]byte, len(inputs))
	for i := range files {
		file := &files[i]
		data, err := readSource(sources[file.Path], min(maxFileBytes, maxTotalBytes-total))
		if err != nil {
			return nil, nil, fmt.Errorf("manifest file %d: %w", i+1, err)
		}
		if fmt.Sprintf("sha256:%x", sha256.Sum256(data)) != file.Hash {
			return nil, nil, fmt.Errorf("manifest file %d does not match its SHA-256 digest", i+1)
		}
		file.Size = int64(len(data))
		total += len(data)
		payloads[file.Path] = data
	}
	return files, payloads, nil
}

func readSource(path string, limit int) ([]byte, error) {
	info, err := os.Stat(path)
	if err != nil || !info.Mode().IsRegular() {
		return nil, errors.New("source must be a readable regular file")
	}
	file, err := os.Open(path)
	if err != nil {
		return nil, errors.New("cannot open source file")
	}
	defer file.Close()
	info, err = file.Stat()
	if err != nil || !info.Mode().IsRegular() {
		return nil, errors.New("source must be a readable regular file")
	}
	if info.Size() > int64(limit) {
		return nil, errors.New("source exceeds the 10 MiB file limit or 50 MiB total limit")
	}
	data, err := io.ReadAll(io.LimitReader(file, int64(limit)+1))
	if err != nil {
		return nil, errors.New("cannot read source file")
	}
	if len(data) > limit {
		return nil, errors.New("source exceeds the 10 MiB file limit or 50 MiB total limit")
	}
	return data, nil
}

type uploadTarget struct {
	Path    string            `json:"path"`
	URL     string            `json:"url"`
	Method  string            `json:"method"`
	Headers map[string]string `json:"headers"`
	Expires time.Time         `json:"expires"`
}

// localFileClient sends raw bytes through the endpoint-bound Hub transport.
// No server-provided URL or headers cross this interface.
type localFileClient interface {
	PutFile(context.Context, []string, url.Values, []byte) (hub.Response, error)
}

func checkTargets(client hubClient, skillID, number string, targets []uploadTarget, payloads map[string][]byte) (map[string]bool, error) {
	if len(targets) != len(payloads) {
		return nil, errors.New("the Hub did not return exactly one upload target per file")
	}
	base, ok := httpsURL(client.Endpoint())
	if !ok {
		return nil, errors.New("invalid configured Hub endpoint")
	}
	local := make(map[string]bool, len(targets))
	seenURLs := make(map[string]bool, len(targets))
	for _, target := range targets {
		parsed, ok := httpsURL(target.URL)
		_, expected := payloads[target.Path]
		_, seen := local[target.Path]
		if !ok || !expected || seen || seenURLs[target.URL] || target.Method != http.MethodPut || !time.Now().Before(target.Expires) {
			return nil, errors.New("the Hub returned an invalid, duplicate, or expired upload target")
		}
		seenURLs[target.URL] = true
		for header, value := range target.Headers {
			if !strings.EqualFold(header, "Content-Type") || value != "application/octet-stream" || len(target.Headers) != 1 {
				return nil, errors.New("the Hub returned an unsupported upload header")
			}
		}
		expectedPath := "/skills/" + skillID + "/files/" + target.Path
		hubPath := parsed.Path == "/api/v1"+expectedPath || parsed.Path == base.Path+expectedPath
		if hubPath {
			if !strings.EqualFold(parsed.Host, base.Host) ||
				parsed.RawQuery != (url.Values{"version": {number}}).Encode() || len(target.Headers) != 1 {
				return nil, errors.New("the Hub upload target does not identify the expected draft file")
			}
			if _, ok := client.(localFileClient); !ok {
				return nil, errors.New("this provider build does not support raw Hub uploads")
			}
			local[target.Path] = true
		} else {
			if parsed.RawQuery == "" {
				return nil, errors.New("the storage upload target is not a signed HTTPS URL")
			}
			local[target.Path] = false
		}
	}
	return local, nil
}

func signedHTTPClient(transport http.RoundTripper) *http.Client {
	if transport == nil {
		direct := http.DefaultTransport.(*http.Transport).Clone()
		direct.Proxy = nil
		direct.TLSClientConfig = &tls.Config{MinVersion: tls.VersionTLS12}
		direct.Protocols = new(http.Protocols)
		direct.Protocols.SetHTTP1(true)
		transport = direct
	}
	return &http.Client{
		Transport: transport,
		Timeout:   30 * time.Second,
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
}

func putSigned(ctx context.Context, client *http.Client, target string, headers map[string]string, data []byte) error {
	// Pass a reader that does not let the transport reconstruct the body.
	req, err := http.NewRequestWithContext(ctx, http.MethodPut, target, io.NopCloser(bytes.NewReader(data)))
	if err != nil {
		return errors.New("cannot construct signed upload request")
	}
	req.ContentLength = int64(len(data))
	if len(data) == 0 {
		req.Body = http.NoBody
	}
	if len(headers) != 0 {
		req.Header.Set("Content-Type", "application/octet-stream")
	}
	resp, err := client.Do(req)
	if err != nil {
		return errors.New("could not complete signed HTTPS upload")
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK && resp.StatusCode != http.StatusCreated && resp.StatusCode != http.StatusNoContent {
		return fmt.Errorf("signed upload returned HTTP %d", resp.StatusCode)
	}
	return nil
}

func checkDraft(ctx context.Context, client hubClient, expected version) error {
	current, err := readVersion(ctx, client, expected.SkillID, expected.ID)
	if err != nil {
		return err
	}
	if !isDraft(current, expected.SkillID, expected.Number, expected.PublisherID) {
		return errors.New("the version is no longer the expected empty draft")
	}
	return nil
}

func isDraft(item version, skillID, number, owner string) bool {
	return item.SkillID == skillID && uuid.MatchString(item.ID) && item.Number == number &&
		item.PublisherID == owner && item.Status == "draft" && item.Hash == "" && item.HashV2 == "" && len(item.Files) == 0
}

func publishRevision(ctx context.Context, client hubClient, signed *http.Client, skillID, number string, inputs []publishFileInput) error {
	if !uuid.MatchString(skillID) || len(number) > 128 || !versionNumber.MatchString(number) {
		return errors.New("publication requires a lowercase skill UUID and a valid semantic version")
	}
	files, payloads, err := prepareFiles(inputs)
	if err != nil {
		return err
	}
	owner, err := actor(ctx, client)
	if err != nil {
		return err
	}
	parent, err := readSkill(ctx, client, skillID)
	if err != nil {
		return err
	}
	if !parent.ownedBy(owner) || parent.Status != "active" {
		return errors.New("publication requires an active skill owned by the authenticated user")
	}
	versions, err := listVersions(ctx, client, skillID)
	if err != nil {
		return err
	}
	for _, item := range versions {
		if item.Number == number {
			return errors.New("this revision already exists; the provider will not resume or republish it")
		}
	}

	draft, targets, err := createDraft(ctx, client, skillID, number, owner, files)
	if err != nil {
		return err
	}
	local, err := checkTargets(client, skillID, number, targets, payloads)
	if err != nil {
		return fmt.Errorf("%w; the draft may remain", err)
	}
	if err := checkDraft(ctx, client, draft); err != nil {
		return fmt.Errorf("verify draft before upload: %w", err)
	}
	for i, target := range targets {
		if !time.Now().Before(target.Expires) {
			return errors.New("an upload target expired; the draft remains")
		}
		if local[target.Path] {
			route := append(skillRoute(skillID, "files"), strings.Split(target.Path, "/")...)
			response, uploadErr := client.(localFileClient).PutFile(ctx, route, url.Values{"version": {number}}, payloads[target.Path])
			if uploadErr != nil || response.StatusCode != http.StatusOK {
				return fmt.Errorf("Hub upload %d did not return success; the draft may remain", i+1)
			}
		} else if err := putSigned(ctx, signed, target.URL, target.Headers, payloads[target.Path]); err != nil {
			return fmt.Errorf("upload %d: %w; the draft may remain", i+1, err)
		}
	}
	if err := checkDraft(ctx, client, draft); err != nil {
		return fmt.Errorf("verify draft before finalize: %w", err)
	}
	return finalizeDraft(ctx, client, draft, files)
}

func createDraft(ctx context.Context, client hubClient, skillID, number, owner string, files []manifestFile) (version, []uploadTarget, error) {
	type fileRequest struct {
		Path string `json:"path"`
		Size int64  `json:"size"`
	}
	body := struct {
		Number string        `json:"version"`
		Files  []fileRequest `json:"files"`
	}{Number: number, Files: make([]fileRequest, 0, len(files))}
	for _, file := range files {
		body.Files = append(body.Files, fileRequest{file.Path, file.Size})
	}
	var response struct {
		Draft   version        `json:"version"`
		Targets []uploadTarget `json:"uploadUrls"`
	}
	err := exchange(ctx, client, http.MethodPost, skillRoute(skillID, "versions"), nil, body, &response, http.StatusCreated)
	if err != nil {
		return version{}, nil, fmt.Errorf("draft creation not verified: %w; the request was not repeated, inspect the revision before acting again", err)
	}
	if !isDraft(response.Draft, skillID, number, owner) {
		return version{}, nil, errors.New("the Hub did not return the expected empty draft and publisher")
	}
	return response.Draft, response.Targets, nil
}

func finalizeDraft(ctx context.Context, client hubClient, draft version, files []manifestFile) error {
	body := struct {
		Number   string `json:"version"`
		Manifest struct {
			Files []manifestFile `json:"files"`
		} `json:"manifest"`
	}{Number: draft.Number}
	body.Manifest.Files = files
	var written version
	writeErr := exchange(ctx, client, http.MethodPost, skillRoute(draft.SkillID, "finalize"), nil, body, &written, http.StatusOK)
	// Always try a read-back. Even a matching read-back does not attribute a
	// published version to this invocation without a usable write response.
	observed, readErr := readVersion(ctx, client, draft.SkillID, draft.ID)
	expectedHash, expectedHashV2 := contentHashes(files)
	matches := func(item version) bool {
		return item.ID == draft.ID && item.Number == draft.Number && item.PublisherID == draft.PublisherID &&
			item.Status == "published" && item.Hash == expectedHash && (item.HashV2 == "" || item.HashV2 == expectedHashV2) &&
			slices.Equal(item.Files, files)
	}
	if writeErr == nil && written.validate(draft.SkillID) == nil && matches(written) &&
		readErr == nil && matches(observed) && observed.HashV2 == written.HashV2 {
		return nil
	}
	if writeErr != nil {
		return fmt.Errorf("finalization not verified: %w; the request was not repeated, inspect the revision before acting again", writeErr)
	}
	if readErr != nil {
		return fmt.Errorf("published read-back failed: %w; the request was not repeated", readErr)
	}
	return errors.New("the Hub did not confirm the same published revision, manifest, and content hash; the request was not repeated")
}
