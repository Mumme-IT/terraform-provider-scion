package skills

import (
	"context"
	"crypto/x509"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Mumme-IT/scion-terraform-provider/internal/hub"
)

const (
	testSkill     = "19836db1-5224-4247-a66b-72ad4bc8402f"
	testDraft     = "934ef971-8910-4b24-ab68-e2db6298223b"
	testOwner     = "13fca742-b90f-4d21-a889-fd35587a71e0"
	testOther     = "bb25896b-1ae7-4f4e-9aae-604e8788013b"
	testFileHash  = "sha256:5891b5b522d5df086d0ff0b110fbd9d21bb4fc7163af34d08286a2e846f6be03"
	testHashV1    = "sha256:b48866e42dfee8c6a812516b4aff622544b5781ee28edeaea089f577747c1dab"
	testHashV2    = "sha256:857d87a5472b25d0f562cba11e0256c57fab64679bd2e7325d0f4101a868f0c1"
	testToken     = "scion-fixture-private-token"
	testSignature = "scion-fixture-private-signature"
)

func TestPublishPreflightRejectsMissingManifestFileAndBadHash(t *testing.T) {
	source := makeSource(t)
	for _, file := range []publishFileInput{
		{Path: "NOT-SKILL.md", Source: source, SHA256: testFileHash},
		{Path: "SKILL.md", Source: source, SHA256: "sha256:" + strings.Repeat("0", 64)},
	} {
		fixture := newPublicationFixture(t, "")
		if err := publishRevision(t.Context(), fixture.client, nil, testSkill, "1.2.3", []publishFileInput{file}); err == nil {
			t.Fatal("expected invalid local content to fail before contacting the Hub")
		}
		fixture.check(t)
	}
}

func makeSource(t *testing.T) string {
	t.Helper()
	source := filepath.Join(t.TempDir(), "skill.txt")
	if err := os.WriteFile(source, []byte("hello\n"), 0600); err != nil {
		t.Fatal(err)
	}
	return source
}

func TestPublishRevisionContract(t *testing.T) {
	tests := []struct {
		name  string
		want  string
		calls []string
	}{
		{"signed", "", []string{"actor", "skill", "list", "create", "version", "put", "version", "finalize", "version"}},
		{"local", "", []string{"actor", "skill", "list", "create", "version", "put", "version", "finalize", "version"}},
		{"occupied", "already exists", []string{"actor", "skill", "list"}},
		{"incomplete", "complete version list", []string{"actor", "skill", "list"}},
		{"collision", "HTTP 409", []string{"actor", "skill", "list", "create"}},
		{"lost create", "request was not repeated", []string{"actor", "skill", "list", "create"}},
		{"foreign draft", "expected empty draft", []string{"actor", "skill", "list", "create"}},
		{"draft switched", "no longer the expected empty draft", []string{"actor", "skill", "list", "create", "version", "put", "version"}},
		{"missing target", "exactly one upload target", []string{"actor", "skill", "list", "create"}},
		{"expired target", "invalid, duplicate, or expired upload target", []string{"actor", "skill", "list", "create"}},
		{"foreign Hub target", "does not identify the expected draft file", []string{"actor", "skill", "list", "create"}},
		{"foreign header", "unsupported upload header", []string{"actor", "skill", "list", "create"}},
		{"missing stored file", "HTTP 400", []string{"actor", "skill", "list", "create", "version", "put", "version", "finalize", "version"}},
		{"finalize collision", "HTTP 409", []string{"actor", "skill", "list", "create", "version", "put", "version", "finalize", "version"}},
		{"lost finalize", "request was not repeated", []string{"actor", "skill", "list", "create", "version", "put", "version", "finalize", "version"}},
		{"bad read-back hash", "did not confirm the same published revision", []string{"actor", "skill", "list", "create", "version", "put", "version", "finalize", "version"}},
		{"missing read-back hash v2", "did not confirm the same published revision", []string{"actor", "skill", "list", "create", "version", "put", "version", "finalize", "version"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			fixture := newPublicationFixture(t, tt.name)
			client := signedHTTPClient(fixture.server.Client().Transport)
			err := publishRevision(t.Context(), fixture.client, client, testSkill, "1.2.3", []publishFileInput{
				{Path: "SKILL.md", Source: makeSource(t), SHA256: testFileHash},
			})
			if (err != nil) != (tt.want != "") || err != nil && !strings.Contains(err.Error(), tt.want) {
				t.Fatalf("publication error = %v; want %q", err, tt.want)
			}
			if err != nil && (strings.Contains(err.Error(), testToken) || strings.Contains(err.Error(), testSignature) || strings.Contains(err.Error(), "hello")) {
				t.Fatal("publication error exposes private transfer information")
			}
			fixture.check(t, tt.calls...)
			if tt.name == "lost create" || tt.name == "lost finalize" || tt.name == "finalize collision" || tt.name == "signed" {
				err := publishRevision(t.Context(), fixture.client, client, testSkill, "1.2.3", []publishFileInput{
					{Path: "SKILL.md", Source: makeSource(t), SHA256: testFileHash},
				})
				if err == nil || !strings.Contains(err.Error(), "already exists") {
					t.Fatal("a second invocation did not refuse the existing revision")
				}
				fixture.check(t, append(tt.calls, "actor", "skill", "list")...)
			}
		})
	}
}

type publicationFixture struct {
	mode                       string
	server                     *httptest.Server
	client                     hubClient
	calls                      []string
	mu                         sync.Mutex
	draft, uploaded, published bool
}

func newPublicationFixture(t *testing.T, mode string) *publicationFixture {
	t.Helper()
	f := &publicationFixture{mode: mode, draft: mode == "occupied"}
	f.server = httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		defer f.mu.Unlock()
		f.handle(t, w, r)
	}))
	t.Cleanup(f.server.Close)
	roots := x509.NewCertPool()
	roots.AddCert(f.server.Certificate())
	client, err := hub.NewWithRootCAs(f.server.URL, testToken, roots)
	if err != nil {
		t.Fatal(err)
	}
	f.client = client
	if mode == "local" {
		f.client = &fixtureLocalClient{client, f.server.Client()}
	}
	return f
}

func (f *publicationFixture) check(t *testing.T, want ...string) {
	t.Helper()
	f.mu.Lock()
	defer f.mu.Unlock()
	if !slices.Equal(f.calls, want) {
		t.Fatalf("Hub calls = %v; want %v", f.calls, want)
	}
}

func writeJSON(t *testing.T, w http.ResponseWriter, code int, value any) {
	t.Helper()
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	if err := json.NewEncoder(w).Encode(value); err != nil {
		t.Error(err)
	}
}

func (f *publicationFixture) handle(t *testing.T, w http.ResponseWriter, r *http.Request) {
	parent := "/api/v1/skills/" + testSkill
	remote := r.URL.Path == "/storage/skill"
	wantAuth := "Bearer " + testToken
	if remote {
		wantAuth = ""
	}
	if r.Header.Get("Authorization") != wantAuth || r.Header.Get("Cookie") != "" {
		t.Error("unexpected authorization on fixture request")
		w.WriteHeader(http.StatusUnauthorized)
		return
	}
	item := version{ID: testDraft, SkillID: testSkill, Number: "1.2.3", PublisherID: testOwner, Status: "draft"}
	published := []manifestFile{{Path: "SKILL.md", Hash: testFileHash, Size: 6, Mode: "0644"}}
	if f.published {
		item.Status, item.Hash, item.HashV2, item.Files = "published", testHashV1, testHashV2, published
	}
	switch {
	case r.Method == http.MethodGet && r.URL.Path == "/api/v1/auth/me":
		f.calls = append(f.calls, "actor")
		writeJSON(t, w, http.StatusOK, map[string]string{"id": testOwner, "principalKind": "user"})
	case r.Method == http.MethodGet && r.URL.Path == parent:
		f.calls = append(f.calls, "skill")
		writeJSON(t, w, http.StatusOK, skill{ID: testSkill, Owner: testOwner, Name: "fixture", Slug: "fixture", scope: scope{Kind: "global"}, Status: "active"})
	case r.Method == http.MethodGet && r.URL.Path == parent+"/versions":
		f.calls = append(f.calls, "list")
		rows := []version{}
		if f.draft {
			rows = append(rows, item)
		}
		count := len(rows)
		if f.mode == "incomplete" {
			count++
		}
		writeJSON(t, w, http.StatusOK, struct {
			Items []version `json:"items"`
			Total int       `json:"totalCount,omitempty"`
		}{rows, count})
	case r.Method == http.MethodPost && r.URL.Path == parent+"/versions":
		f.calls = append(f.calls, "create")
		var create struct {
			Number string `json:"version"`
			Files  []struct {
				Path string `json:"path"`
				Size int    `json:"size"`
			} `json:"files"`
		}
		if err := json.NewDecoder(r.Body).Decode(&create); err != nil || create.Number != "1.2.3" ||
			len(create.Files) != 1 || create.Files[0].Path != "SKILL.md" || create.Files[0].Size != 6 {
			t.Error("invalid draft creation body")
		}
		if f.mode == "collision" {
			writeJSON(t, w, http.StatusConflict, map[string]string{"message": testSignature})
			return
		}
		f.draft = true
		if f.mode == "lost create" {
			dropResponse(t, w)
			return
		}
		if f.mode == "foreign draft" {
			item.PublisherID = testOther
		}
		targets := []uploadTarget{{Path: "SKILL.md", URL: f.server.URL + "/storage/skill?sig=" + testSignature, Method: http.MethodPut, Expires: time.Now().Add(time.Minute)}}
		switch f.mode {
		case "local":
			targets[0].URL = f.server.URL + parent + "/files/SKILL.md?version=1.2.3"
			targets[0].Headers = map[string]string{"Content-Type": "application/octet-stream"}
		case "missing target":
			targets = nil
		case "expired target":
			targets[0].Expires = time.Now().Add(-time.Minute)
		case "foreign Hub target":
			targets[0].URL = "https://127.0.0.1:1" + parent + "/files/SKILL.md?version=1.2.3"
			targets[0].Headers = map[string]string{"Content-Type": "application/octet-stream"}
		case "foreign header":
			targets[0].Headers = map[string]string{"Authorization": "Bearer " + testToken}
		}
		writeJSON(t, w, http.StatusCreated, map[string]any{"version": item, "uploadUrls": targets})
	case r.Method == http.MethodGet && r.URL.Path == parent+"/versions/"+testDraft:
		f.calls = append(f.calls, "version")
		if f.mode == "draft switched" && f.uploaded {
			item.PublisherID = testOther
		}
		if f.mode == "bad read-back hash" && f.published {
			item.Hash = "incorrect"
		}
		if f.mode == "missing read-back hash v2" && f.published {
			item.HashV2 = ""
		}
		writeJSON(t, w, http.StatusOK, item)
	case r.Method == http.MethodPut && (remote || r.URL.Path == parent+"/files/SKILL.md"):
		f.calls = append(f.calls, "put")
		body, err := io.ReadAll(r.Body)
		if !f.draft || f.uploaded || err != nil || string(body) != "hello\n" {
			t.Error("invalid raw upload or repeated upload")
		}
		if remote && r.URL.Query().Get("sig") != testSignature ||
			!remote && (r.URL.Query().Get("version") != "1.2.3" || r.Header.Get("Content-Type") != "application/octet-stream") {
			t.Error("invalid upload target query or headers")
		}
		f.uploaded = true
		w.WriteHeader(http.StatusOK)
	case r.Method == http.MethodPost && r.URL.Path == parent+"/finalize":
		f.calls = append(f.calls, "finalize")
		var finalize struct {
			Number   string `json:"version"`
			Manifest struct {
				Files []manifestFile `json:"files"`
			} `json:"manifest"`
		}
		if err := json.NewDecoder(r.Body).Decode(&finalize); err != nil || f.published || !f.uploaded ||
			finalize.Number != "1.2.3" || !slices.Equal(finalize.Manifest.Files, published) {
			t.Error("invalid finalization body or repeated publication")
		}
		if f.mode == "missing stored file" {
			writeJSON(t, w, http.StatusBadRequest, map[string]string{"message": testSignature})
			return
		}
		f.published = true
		switch f.mode {
		case "finalize collision":
			writeJSON(t, w, http.StatusConflict, map[string]string{"message": testSignature})
			return
		case "lost finalize":
			dropResponse(t, w)
			return
		}
		item.Status, item.Hash, item.HashV2, item.Files = "published", testHashV1, testHashV2, published
		writeJSON(t, w, http.StatusOK, item)
	default:
		t.Errorf("unexpected Hub operation %s %s", r.Method, r.URL.Path)
		w.WriteHeader(http.StatusNotFound)
	}
}

func dropResponse(t *testing.T, w http.ResponseWriter) {
	t.Helper()
	conn, _, err := http.NewResponseController(w).Hijack()
	if err != nil {
		t.Error(err)
		return
	}
	conn.Close()
}

type fixtureLocalClient struct {
	*hub.Client
	transport *http.Client
}

func (f *fixtureLocalClient) PutFile(ctx context.Context, route []string, query url.Values, data []byte) (hub.Response, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodPut, f.Endpoint()+"/"+strings.Join(route, "/")+"?"+query.Encode(), strings.NewReader(string(data)))
	if err != nil {
		return hub.Response{}, err
	}
	req.Header.Set("Authorization", "Bearer "+testToken)
	req.Header.Set("Content-Type", "application/octet-stream")
	result, err := f.transport.Do(req)
	if err != nil {
		return hub.Response{}, err
	}
	defer result.Body.Close()
	return hub.Response{StatusCode: result.StatusCode}, nil
}

func TestSignedUploadDoesNotSendCredentialsOrFollowRedirect(t *testing.T) {
	destination := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		t.Error("followed a signed upload redirect")
		w.WriteHeader(http.StatusNoContent)
	}))
	defer destination.Close()
	signature := "private-url-signature"
	content := "private upload bytes"
	source := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPut || r.URL.Query().Get("sig") != signature {
			t.Error("did not preserve the signed PUT")
		}
		if r.Header.Get("Authorization") != "" || r.Header.Get("Cookie") != "" {
			t.Error("sent credentials to a signed target")
		}
		body, err := io.ReadAll(r.Body)
		if err != nil || string(body) != content {
			t.Error("did not send the verified bytes")
		}
		http.Redirect(w, r, destination.URL, http.StatusTemporaryRedirect)
	}))
	defer source.Close()
	err := putSigned(context.Background(), signedHTTPClient(source.Client().Transport), source.URL+"/skill?sig="+signature, nil, []byte(content))
	if err == nil || !strings.Contains(err.Error(), "307") || strings.Contains(err.Error(), signature) || strings.Contains(err.Error(), content) {
		t.Fatalf("expected a safe redirect refusal")
	}
}

func TestSignedUploadScrubsTransportError(t *testing.T) {
	client := signedHTTPClient(roundTripFunc(func(*http.Request) (*http.Response, error) {
		return nil, errors.New("private-url-signature private upload bytes")
	}))
	err := putSigned(context.Background(), client, "https://local.invalid/skill?sig=private-url-signature", nil, []byte("private upload bytes"))
	if err == nil || strings.Contains(err.Error(), "private") {
		t.Fatal("expected a sanitized transport error")
	}
}

type roundTripFunc func(*http.Request) (*http.Response, error)

func (fn roundTripFunc) RoundTrip(req *http.Request) (*http.Response, error) {
	return fn(req)
}
