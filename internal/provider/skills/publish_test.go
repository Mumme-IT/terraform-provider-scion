package skills

import (
	"context"
	"crypto/x509"
	"encoding/json"
	"errors"
	"io"
	"net"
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
	"github.com/Mumme-IT/scion-terraform-provider/internal/signedupload"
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
	testBucket    = "fixture-bucket"
	testStorage   = "hubs/local/skills/groves/" + testOther + "/fixture"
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
		{"proxy", "", []string{"actor", "skill", "list", "create", "version", "put", "version", "finalize", "version"}},
		{"occupied", "already exists", []string{"actor", "skill", "list"}},
		{"incomplete", "complete version list", []string{"actor", "skill", "list"}},
		{"collision", "HTTP 409", []string{"actor", "skill", "list", "create"}},
		{"lost create", "request was not repeated", []string{"actor", "skill", "list", "create"}},
		{"foreign draft", "expected empty draft", []string{"actor", "skill", "list", "create"}},
		{"draft switched", "no longer the expected empty draft", []string{"actor", "skill", "list", "create", "version", "put", "version"}},
		{"missing target", "exactly one upload target", []string{"actor", "skill", "list", "create"}},
		{"expired target", "invalid, duplicate, or expired upload target", []string{"actor", "skill", "list", "create"}},
		{"foreign Hub target", "does not identify the expected signed draft file", []string{"actor", "skill", "list", "create"}},
		{"HTTP foreign Hub target", "the Hub returned an invalid, duplicate, or expired upload target", []string{"actor", "skill", "list", "create"}},
		{"HTTP port 80 target", "the Hub returned an invalid, duplicate, or expired upload target", []string{"actor", "skill", "list", "create"}},
		{"HTTP signed target", "the Hub returned an invalid, duplicate, or expired upload target", []string{"actor", "skill", "list", "create"}},
		{"foreign signed target", "does not identify the expected signed draft file", []string{"actor", "skill", "list", "create"}},
		{"expired signed target", "does not identify the expected signed draft file", []string{"actor", "skill", "list", "create"}},
		{"wrong signed path", "does not identify the expected signed draft file", []string{"actor", "skill", "list", "create"}},
		{"foreign header", "does not identify the expected signed draft file", []string{"actor", "skill", "list", "create"}},
		{"missing stored file", "HTTP 400", []string{"actor", "skill", "list", "create", "version", "put", "version", "finalize", "version"}},
		{"finalize collision", "HTTP 409", []string{"actor", "skill", "list", "create", "version", "put", "version", "finalize", "version"}},
		{"lost finalize", "request was not repeated", []string{"actor", "skill", "list", "create", "version", "put", "version", "finalize", "version"}},
		{"bad read-back hash", "did not confirm the same published revision", []string{"actor", "skill", "list", "create", "version", "put", "version", "finalize", "version"}},
		{"missing read-back hash v2", "did not confirm the same published revision", []string{"actor", "skill", "list", "create", "version", "put", "version", "finalize", "version"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			fixture := newPublicationFixture(t, tt.name)
			client := fixture.signedClient()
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

func TestPublishChecksPinnedUploadTargetEncodingAndScope(t *testing.T) {
	client, err := hub.New("https://hub.invalid/scion", testToken)
	if err != nil {
		t.Fatal(err)
	}
	parent := fixtureProjectSkill()
	parent.Slug = "renamed"
	const path = "nested/ space%#?.txt"
	const number = "1.2.3+build.7"
	base := "https://hub.invalid"
	hubPath := "/api/v1/skills/" + testSkill + "/files/"
	rawQuery := "version=1.2.3%2Bbuild.7"
	rawLocal := base + hubPath + path + "&" + rawQuery // The literal path already contains '?'.
	escapedLocal := base + hubPath + "nested/%20space%25%23%3F.txt?" + rawQuery
	httpLocal := strings.Replace(escapedLocal, "https://", "http://", 1)
	now := time.Now().UTC()
	gcsPath := "/" + testBucket + "/" + testStorage + "/1.2.3%2Bbuild.7/nested/%20space%25%23%3F.txt"
	gcs := "https://storage.googleapis.com" + gcsPath + "?" + fixtureGCSQuery(now)
	for _, tt := range []struct {
		name, target string
		localHeaders bool
		want         string
	}{
		{"literal local path", rawLocal, true, "local"},
		{"escaped local path", escapedLocal, true, "local"},
		{"HTTP literal local path", strings.Replace(rawLocal, "https://", "http://", 1), true, "local"},
		{"HTTP escaped local path", httpLocal, true, "local"},
		{"HTTP escaped local path delimiter", strings.Replace(httpLocal, "nested/", "nested%2F", 1), true, ""},
		{"HTTP local without octet-stream", httpLocal, false, ""},
		{"HTTP local duplicate query", httpLocal + "&version=2.0.0", true, ""},
		{"escaped local path delimiter", strings.Replace(escapedLocal, "nested/", "nested%2F", 1), true, ""},
		{"local without octet-stream", escapedLocal, false, ""},
		{"local revision changed", strings.Replace(escapedLocal, rawQuery, "version=2.0.0", 1), true, ""},
		{"local duplicate query", escapedLocal + "&version=2.0.0", true, ""},
		{"local foreign origin", strings.Replace(escapedLocal, "hub.invalid", "foreign.invalid", 1), true, ""},
		{"local wrong skill", strings.Replace(escapedLocal, testSkill, testDraft, 1), true, ""},
		{"GCS project object", gcs, false, "signed"},
		{"GCS wrong bucket", strings.Replace(gcs, testBucket, "different-bucket", 1), false, ""},
		{"GCS wrong project", strings.Replace(gcs, testOther, testOwner, 1), false, ""},
		{"GCS wrong skill slug", strings.Replace(gcs, "/fixture/", "/other-skill/", 1), false, ""},
		{"GCS wrong version", strings.Replace(gcs, "/1.2.3%2Bbuild.7/", "/2.0.0/", 1), false, ""},
		{"GCS wrong file", strings.Replace(gcs, "nested/", "other/", 1), false, ""},
		{"GCS escaped path delimiter", strings.Replace(gcs, "nested/", "nested%2F", 1), false, ""},
		{"GCS wrong path encoding", strings.Replace(gcs, "%20space", "+space", 1), false, ""},
		{"GCS invalid authority", strings.Replace(gcs, "storage.googleapis.com", "storage.googleapis.com.foreign.invalid", 1), false, ""},
		{"GCS trailing DNS dot", strings.Replace(gcs, "storage.googleapis.com", "storage.googleapis.com.", 1), false, ""},
		{"GCS explicit default port", strings.Replace(gcs, "storage.googleapis.com", "storage.googleapis.com:443", 1), false, ""},
		{"GCS invalid port", strings.Replace(gcs, "storage.googleapis.com", "storage.googleapis.com:444", 1), false, ""},
		{"GCS unexpected userinfo", strings.Replace(gcs, "storage.googleapis.com", "private@storage.googleapis.com", 1), false, ""},
		{"GCS turned Hub target", strings.Replace(gcs, "storage.googleapis.com", "hub.invalid", 1), false, ""},
		{"GCS arbitrary query", strings.Split(gcs, "?")[0] + "?sig=" + testSignature, false, ""},
		{"GCS expired signature", strings.Split(gcs, "?")[0] + "?" + fixtureGCSQuery(now.Add(-time.Hour)), false, ""},
		{"GCS excessive signature TTL", strings.Replace(gcs, "Expires=900", "Expires=901", 1), false, ""},
		{"GCS incorrect signature shape", strings.Replace(gcs, strings.Repeat("ab", 256), "ab", 1), false, ""},
		{"GCS unexpected version query", gcs + "&" + rawQuery, false, ""},
		{"GCS unexpected headers", gcs, true, ""},
	} {
		t.Run(tt.name, func(t *testing.T) {
			headers := map[string]string{}
			if tt.localHeaders {
				headers["Content-Type"] = "application/octet-stream"
			}
			targets := []uploadTarget{{Path: path, URL: tt.target, Method: http.MethodPut, Headers: headers, Expires: now.Add(time.Minute)}}
			verified, err := checkTargets(client, parent, number, targets, map[string][]byte{path: nil})
			if tt.want == "" {
				if err == nil || strings.Contains(err.Error(), tt.target) {
					t.Fatal("expected a safe rejection")
				}
			} else if target, ok := verified[path]; err != nil || !ok || (target == nil) != (tt.want == "local") {
				t.Fatalf("expected %s classification: %v", tt.want, err)
			}
		})
	}
}

func TestPublishRejectsMixOfLocalAndSignedTargets(t *testing.T) {
	client, err := hub.New("https://hub.invalid", testToken)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	targets := []uploadTarget{
		{Path: "SKILL.md", Method: http.MethodPut, Expires: now.Add(time.Minute),
			URL:     "https://hub.invalid/api/v1/skills/" + testSkill + "/files/SKILL.md?version=1.2.3",
			Headers: map[string]string{"Content-Type": "application/octet-stream"}},
		{Path: "more.md", Method: http.MethodPut, Expires: now.Add(time.Minute),
			URL: "https://storage.googleapis.com/" + testBucket + "/" + testStorage + "/1.2.3/more.md?" + fixtureGCSQuery(now)},
	}
	_, err = checkTargets(client, fixtureProjectSkill(), "1.2.3", targets, map[string][]byte{"SKILL.md": nil, "more.md": nil})
	if err == nil || !strings.Contains(err.Error(), "mix of local and signed") {
		t.Fatal("mixed backends did not fail closed")
	}
}

func fixtureGCSQuery(now time.Time) string {
	return url.Values{
		"X-Goog-Algorithm":     {"GOOG4-RSA-SHA256"},
		"X-Goog-Credential":    {"fixtures@example.invalid/" + now.Format("20060102") + "/auto/storage/goog4_request"},
		"X-Goog-Date":          {now.Format("20060102T150405Z")},
		"X-Goog-Expires":       {"900"},
		"X-Goog-SignedHeaders": {"host"},
		"X-Goog-Signature":     {strings.Repeat("ab", 256)},
	}.Encode()
}

func fixtureProjectSkill() skill {
	return skill{
		ID: testSkill, Owner: testOwner, Name: "fixture", Slug: "fixture", Status: "active",
		scope: scope{Kind: "project", ID: testOther}, StorageBucket: testBucket, StoragePath: testStorage,
	}
}

type publicationFixture struct {
	mode                       string
	server, storage            *httptest.Server
	client                     *hub.Client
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
	f.storage = httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		defer f.mu.Unlock()
		f.handle(t, w, r)
	}))
	t.Cleanup(f.storage.Close)
	roots := x509.NewCertPool()
	roots.AddCert(f.server.Certificate())
	client, err := hub.NewWithRootCAs(f.server.URL, testToken, roots)
	if err != nil {
		t.Fatal(err)
	}
	f.client = client
	return f
}

func (f *publicationFixture) signedClient() *signedupload.Client {
	return fixtureStorageClient(f.storage)
}

func fixtureStorageClient(storage *httptest.Server) *signedupload.Client {
	transport := storage.Client().Transport.(*http.Transport).Clone()
	transport.DisableKeepAlives = true
	transport.TLSClientConfig.ServerName = "127.0.0.1"
	transport.DialContext = func(ctx context.Context, network, addr string) (net.Conn, error) {
		if addr != "storage.googleapis.com:443" {
			return nil, errors.New("unexpected fixture connection")
		}
		return (&net.Dialer{}).DialContext(ctx, network, storage.Listener.Addr().String())
	}
	return signedupload.NewClient(transport)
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
	remote := r.Host == "storage.googleapis.com"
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
		writeJSON(t, w, http.StatusOK, fixtureProjectSkill())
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
		now := time.Now().UTC()
		targets := []uploadTarget{{
			Path: "SKILL.md", Method: http.MethodPut, Expires: now.Add(15 * time.Minute),
			URL: "https://storage.googleapis.com/" + testBucket + "/" + testStorage + "/1.2.3/SKILL.md?" + fixtureGCSQuery(now),
		}}
		switch f.mode {
		case "local", "proxy", "HTTP foreign Hub target", "HTTP port 80 target":
			origin := f.server.URL
			switch f.mode {
			case "proxy":
				origin = "http://" + r.Host
			case "HTTP foreign Hub target":
				origin = "http://foreign.invalid"
			case "HTTP port 80 target":
				origin = "http://127.0.0.1:80"
			}
			targets[0].URL = origin + parent + "/files/SKILL.md?version=1.2.3"
			targets[0].Headers = map[string]string{"Content-Type": "application/octet-stream"}
		case "HTTP signed target":
			targets[0].URL = strings.Replace(targets[0].URL, "https://", "http://", 1)
		case "missing target":
			targets = nil
		case "expired target":
			targets[0].Expires = time.Now().Add(-time.Minute)
		case "foreign Hub target":
			targets[0].URL = "https://127.0.0.1:1" + parent + "/files/SKILL.md?version=1.2.3"
			targets[0].Headers = map[string]string{"Content-Type": "application/octet-stream"}
		case "foreign signed target":
			targets[0].URL = strings.Replace(targets[0].URL, "https://storage.googleapis.com", f.storage.URL, 1)
		case "expired signed target":
			targets[0].URL = strings.Split(targets[0].URL, "?")[0] + "?" + fixtureGCSQuery(now.Add(-time.Hour))
		case "wrong signed path":
			targets[0].URL = strings.Replace(targets[0].URL, "/fixture/", "/other-skill/", 1)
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
		if remote && (r.URL.Path != "/"+testBucket+"/"+testStorage+"/1.2.3/SKILL.md" ||
			r.URL.Query().Get("X-Goog-Signature") != strings.Repeat("ab", 256) || r.Header.Get("Content-Type") != "") ||
			!remote && (r.TLS == nil || r.URL.Query().Get("version") != "1.2.3" || r.Header.Get("Content-Type") != "application/octet-stream") {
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

func TestSignedUploadDoesNotSendCredentialsOrFollowRedirect(t *testing.T) {
	destination := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		t.Error("followed a signed upload redirect")
		w.WriteHeader(http.StatusNoContent)
	}))
	t.Cleanup(destination.Close)
	content := "private upload bytes"
	source := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPut || r.URL.Query().Get("X-Goog-Signature") != strings.Repeat("ab", 256) {
			t.Error("did not preserve the signed PUT")
		}
		if r.Header.Get("Authorization") != "" || r.Header.Get("Cookie") != "" {
			t.Error("sent credentials to a signed target")
		}
		body, err := io.ReadAll(r.Body)
		if err != nil || string(body) != content {
			t.Error("did not send the verified bytes")
		}
		http.Redirect(w, r, destination.URL, http.StatusSeeOther)
	}))
	t.Cleanup(source.Close)
	status, err := fixtureStorageClient(source).Put(t.Context(), fixtureSignedTarget(t), []byte(content))
	if err != nil || status != http.StatusSeeOther {
		t.Fatal("expected a safe redirect refusal")
	}
}

func TestSignedUploadScrubsTransportError(t *testing.T) {
	client := signedupload.NewClient(roundTripFunc(func(req *http.Request) (*http.Response, error) {
		if req.GetBody != nil {
			t.Error("transport can reconstruct the body")
		}
		return nil, errors.Join(context.DeadlineExceeded, errors.New("private-url-signature private upload bytes"))
	}))
	_, err := client.Put(t.Context(), fixtureSignedTarget(t), []byte("private upload bytes"))
	if !errors.Is(err, context.DeadlineExceeded) || strings.Contains(err.Error(), "private") {
		t.Fatal("expected a sanitized transport error")
	}
}

func fixtureSignedTarget(t *testing.T) *signedupload.Target {
	t.Helper()
	now := time.Now().UTC()
	target, err := signedupload.Validate("https://storage.googleapis.com/"+testBucket+"/skill?"+fixtureGCSQuery(now), testBucket, "skill", nil, now.Add(time.Minute))
	if err != nil {
		t.Fatal(err)
	}
	return target
}

type roundTripFunc func(*http.Request) (*http.Response, error)

func (fn roundTripFunc) RoundTrip(req *http.Request) (*http.Response, error) {
	return fn(req)
}
