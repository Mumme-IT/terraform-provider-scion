package catalog

import (
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

const (
	contentUploadID = "30000000-0000-4000-8000-000000000001"
	fileBody        = "hello\n"
	fileHash        = "sha256:5891b5b522d5df086d0ff0b110fbd9d21bb4fc7163af34d08286a2e846f6be03"
	contentHashV1   = "sha256:b48866e42dfee8c6a812516b4aff622544b5781ee28edeaea089f577747c1dab"
	contentHashV2   = "sha256:30ea7f56dc2cffd3ac1e744a7f5278ffa691ddac27c7d68f82d638017cad515f"
	twoFilesHashV2  = "sha256:c598cd66ca3d90b8f6fb017c69a5668ebdfd2161e8be2e81f6094662cd692057"
	storageBucket   = "fixture-catalog-bucket"
	storageOrigin   = "https://storage.googleapis.com"
	storageAccount  = "fixture-secret-signing-account@example.invalid"
	upstreamError   = "fixture-upstream-raw-error: /tmp/private-local-file https://marker.invalid/private-signed-url?uploadId=redacted"
)

type fixtureContentFile struct {
	path, body, hash, mode string
}

var text = fixtureContentFile{"nested/file.txt", fileBody, fileHash, "0644"}
var script = fixtureContentFile{"z.sh", "#!/bin/sh\n", "sha256:a8076d3d28d21e02012b20eaf7dbf75409a6277134439025f282e368e3305abf", "0755"}
var storageSignature = strings.Repeat("ea", 256)

func (f fixtureContentFile) transfer() map[string]any {
	return map[string]any{"path": f.path, "size": float64(len(f.body))}
}

func (f fixtureContentFile) manifest() map[string]any {
	entry := f.transfer()
	entry["hash"], entry["mode"] = f.hash, f.mode
	return entry
}

type publicationFixture struct {
	mu      sync.Mutex
	kind    catalogKind
	mode    string
	failure string
	lost    bool
	files   []fixtureContentFile
	hash    string
	item    map[string]any
	staged  map[string]string
	counts  map[string]int
	tf      terraformFixture
}

func newPublicationFixture(t *testing.T, kind catalogKind, mode string) *publicationFixture {
	f := &publicationFixture{
		kind: kind, mode: mode, files: []fixtureContentFile{text}, hash: contentHashV2,
		staged: make(map[string]string), counts: make(map[string]int),
	}
	id, status, wrapper := templateID, "pending", "template"
	if kind == harnessConfigKind {
		id, status, wrapper = harnessID, "active", "harnessConfig"
		f.hash = contentHashV1
	}
	f.item = fixtureItem("global", "", id, "example", "example", status)
	if kind == harnessConfigKind {
		f.item["harness"] = "claude"
	}
	collection := "/api/v1/" + kind.collection()
	parent := collection + "/" + id
	contentBase := "hubs/fixture/" + kind.collection() + "/global/example." + id
	f.item["layout"], f.item["storageBucket"], f.item["storagePath"] = "blobs", storageBucket, contentBase
	storagePath := "/" + storageBucket + "/" + contentBase + ".staging/" + contentUploadID + "/"
	var object *httptest.Server
	if mode == "object" {
		object = httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			f.mu.Lock()
			defer f.mu.Unlock()
			for _, name := range []string{"Authorization", "Proxy-Authorization", "Cookie", "Referer", "Content-Type"} {
				if r.Header.Get(name) != "" {
					t.Errorf("object staging received %s", name)
				}
			}
			if r.Method != http.MethodPut || r.Host != "storage.googleapis.com" || !strings.HasPrefix(r.URL.Path, storagePath) ||
				r.URL.Query().Get("X-Goog-Signature") != storageSignature {
				t.Error("object staging request does not match signed upload receipt")
			}
			f.stage(t, w, r, strings.TrimPrefix(r.URL.Path, storagePath))
		}))
		t.Cleanup(object.Close)
	}
	server := catalogServer(t, func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		defer f.mu.Unlock()
		switch {
		case r.Method == http.MethodPost && r.URL.Path == collection:
			if f.counts["create"] != 0 {
				fixtureJSON(t, w, http.StatusConflict, map[string]any{"error": map[string]string{"code": "conflict", "message": upstreamError}})
				return
			}
			f.counts["create"]++
			fixtureJSON(t, w, http.StatusCreated, map[string]any{wrapper: f.item})
		case r.Method == http.MethodGet && r.URL.Path == parent:
			f.counts["read"]++
			w.Header().Set("X-Request-ID", "fixture-readback")
			if f.failure == "readback" && f.counts["finalize"] > 0 {
				fixtureJSON(t, w, http.StatusForbidden, map[string]any{"error": map[string]string{"code": "forbidden", "message": upstreamError}})
				return
			}
			fixtureJSON(t, w, http.StatusOK, f.item)
		case r.Method == http.MethodPost && r.URL.Path == parent+"/upload":
			f.counts["upload"]++
			w.Header().Set("X-Request-ID", "fixture-upload")
			if f.failure == "upload" {
				fixtureJSON(t, w, http.StatusBadRequest, map[string]any{"error": map[string]string{"code": "validation_error", "message": upstreamError}})
				return
			}
			clear(f.staged)
			var requested, targets []any
			for _, file := range f.files {
				requested = append(requested, file.transfer())
				now := time.Now().UTC()
				expires := now.Add(15 * time.Minute)
				headers := map[string]string{"Content-Type": "application/octet-stream"}
				target := "https://" + r.Host + parent + "/files/" + file.path + "?uploadId=" + contentUploadID
				if object != nil {
					if f.failure == "expired-signature" {
						now = now.Add(-time.Hour)
					}
					objectTarget := url.URL{Path: storagePath + file.path, RawQuery: storageQuery(now)}
					target = storageOrigin + objectTarget.String()
					headers = map[string]string{}
				}
				if f.failure == "expiry" {
					expires = time.Now().Add(-time.Minute)
				}
				if f.failure == "header" {
					headers["Authorization"] = "Bearer " + fixtureToken
				}
				switch f.failure {
				case "wrong-object":
					target = strings.Replace(target, "/global/example.", "/global/other.", 1)
				case "wrong-host":
					target = strings.Replace(target, storageOrigin, object.URL, 1)
				case "http-foreign":
					target = "http://foreign.invalid" + parent + "/files/" + file.path + "?uploadId=" + contentUploadID
				case "http-port-80":
					target = "http://127.0.0.1:80" + parent + "/files/" + file.path + "?uploadId=" + contentUploadID
				}
				if mode == "proxy" || f.failure == "http-object" {
					target = "http://" + strings.TrimPrefix(target, "https://")
				}
				targets = append(targets, map[string]any{"path": file.path, "method": "PUT", "expires": expires, "url": target, "headers": headers})
			}
			fixtureBody(t, r, map[string]any{"files": requested})
			fixtureJSON(t, w, http.StatusOK, map[string]any{"uploadId": contentUploadID, "uploadUrls": targets})
		case r.Method == http.MethodPut && strings.HasPrefix(r.URL.Path, parent+"/files/"):
			if r.TLS == nil || object != nil || r.URL.RawQuery != "uploadId="+contentUploadID || r.Header.Get("Content-Type") != "application/octet-stream" {
				t.Error("invalid local staging request")
			}
			f.stage(t, w, r, strings.TrimPrefix(r.URL.Path, parent+"/files/"))
		case r.Method == http.MethodPost && r.URL.Path == parent+"/finalize":
			f.counts["finalize"]++
			w.Header().Set("X-Request-ID", "fixture-finalize")
			f.finalize(t, w, r)
		default:
			t.Errorf("unexpected catalog request: %s %s", r.Method, r.URL.Path)
			w.WriteHeader(http.StatusBadRequest)
		}
	})
	f.tf = newTerraformFixture(t, server)
	if object != nil {
		cert := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: object.Certificate().Raw})
		f.tf.environment = append(f.tf.environment, "SCION_F01_STORAGE_ADDR="+object.Listener.Addr().String(), "SCION_F01_STORAGE_CERT="+string(cert))
	}
	return f
}

func storageQuery(now time.Time) string {
	return url.Values{
		"X-Goog-Algorithm": {"GOOG4-RSA-SHA256"}, "X-Goog-Credential": {storageAccount + "/" + now.Format("20060102") + "/auto/storage/goog4_request"},
		"X-Goog-Date": {now.Format("20060102T150405Z")}, "X-Goog-Expires": {"900"},
		"X-Goog-SignedHeaders": {"host"}, "X-Goog-Signature": {storageSignature},
	}.Encode()
}

func (f *publicationFixture) stage(t *testing.T, w http.ResponseWriter, r *http.Request, name string) {
	t.Helper()
	f.counts["stage"]++
	body, err := io.ReadAll(r.Body)
	if err != nil {
		t.Error("cannot read staged bytes")
	}
	f.staged[name] = string(body)
	if f.failure == "redirect" {
		w.Header().Set("Location", r.URL.Path+"-redirect?"+storageQuery(time.Now().UTC()))
		w.WriteHeader(http.StatusTemporaryRedirect)
		return
	}
	if f.failure == "storage" {
		w.Header().Set("X-Request-ID", "storage-do-not-forward")
		fixtureJSON(t, w, http.StatusBadRequest, map[string]any{"error": map[string]string{"code": "foreign_error", "message": upstreamError}})
		return
	}
	if f.failure == "concurrent" {
		f.item["contentHash"] = contentHashV1
	}
	w.WriteHeader(http.StatusOK)
}

func (f *publicationFixture) finalize(t *testing.T, w http.ResponseWriter, r *http.Request) {
	t.Helper()
	var files []any
	for _, file := range f.files {
		files = append(files, file.manifest())
		if f.staged[file.path] != file.body {
			t.Errorf("finalized without expected bytes for %s", file.path)
		}
	}
	want := map[string]any{"uploadId": contentUploadID, "manifest": map[string]any{"version": "1.0", "files": files}}
	conflict := "harness_config_conflict"
	if f.kind == templateKind {
		expected, _ := f.item["contentHash"].(string)
		want["expectedContentHash"] = expected
		conflict = "template_conflict"
	}
	fixtureBody(t, r, want)
	switch f.failure {
	case "hash":
		fixtureJSON(t, w, http.StatusBadRequest, map[string]any{"error": map[string]string{"code": "validation_error", "message": upstreamError}})
		return
	case "conflict":
		fixtureJSON(t, w, http.StatusConflict, map[string]any{"error": map[string]string{"code": conflict, "message": upstreamError}})
		return
	}
	if f.failure != "lost-before-commit" {
		f.item["status"], f.item["contentHash"], f.item["files"] = "active", f.hash, files
	}
	if f.lost || f.failure == "lost-before-commit" {
		conn, _, err := http.NewResponseController(w).Hijack()
		if err != nil {
			t.Error(err)
			return
		}
		conn.Close()
		return
	}
	fixtureJSON(t, w, http.StatusOK, f.item)
}

func (f *publicationFixture) configure(files []fixtureContentFile, takeover string) {
	f.tf.t.Helper()
	var content strings.Builder
	if files != nil {
		content.WriteString("  content_files = {\n")
		for i, file := range files {
			source := filepath.Join(f.tf.dir, fmt.Sprintf("source-%d", i))
			writeFixture(f.tf.t, source, file.body)
			mode := os.FileMode(0600)
			if file.mode == "0755" {
				mode = 0700
			}
			if err := os.Chmod(source, mode); err != nil {
				f.tf.t.Fatal(err)
			}
			fmt.Fprintf(&content, "    %q = %q\n", file.path, source)
		}
		content.WriteString("  }\n")
	}
	if takeover != "" {
		fmt.Fprintf(&content, "  content_takeover_hash = %q\n", takeover)
	}
	if f.kind == harnessConfigKind {
		content.WriteString("  initial_harness = \"claude\"\n")
	}
	f.tf.config(fmt.Sprintf("resource \"scion_%s\" \"example\" {\n  scope = \"global\"\n  name = \"example\"\n%s}\n", f.kind.typeName(), &content))
}

func (f *publicationFixture) checkCounts(wantCreate, wantUpload, wantStage, wantFinalize int) {
	f.tf.t.Helper()
	f.mu.Lock()
	defer f.mu.Unlock()
	for name, want := range map[string]int{"create": wantCreate, "upload": wantUpload, "stage": wantStage, "finalize": wantFinalize} {
		if f.counts[name] != want {
			f.tf.t.Errorf("%s requests: got %d, want %d", name, f.counts[name], want)
		}
	}
}

func assertNoTransferData(t *testing.T, output string) {
	t.Helper()
	for _, private := range []string{`hello\n`, contentUploadID, storageSignature, storageAccount, storageBucket, "fixture-upstream-raw-error", "private-local-file", "private-signed-url", fixtureToken, "X-Goog-Signature", "?uploadId=", "storage-do-not-forward", "foreign_error"} {
		if strings.Contains(output, private) {
			t.Error("Terraform output contains upload data")
		}
	}
}

func TestTerraformPublishCatalogContent(t *testing.T) {
	for _, kind := range []catalogKind{templateKind, harnessConfigKind} {
		for _, mode := range []string{"local", "proxy", "object"} {
			t.Run(kind.typeName()+"/"+mode, func(t *testing.T) {
				f := newPublicationFixture(t, kind, mode)
				f.mu.Lock()
				f.lost = kind == harnessConfigKind && mode == "object" || kind == templateKind && mode == "local"
				f.mu.Unlock()
				f.configure([]fixtureContentFile{text}, "")
				f.tf.mustRun("plan", "-no-color", "-out=plan")
				plan := f.tf.mustRun("show", "-json", "plan")
				assertCatalogState(t, plan, fileHash, `"managed_manifest"`)
				assertNoTransferData(t, plan)
				f.tf.mustRun("apply", "-no-color", "plan")
				state := f.tf.mustRun("show", "-json")
				assertCatalogState(t, state, `"status":"active"`, `"content_published":true`, fileHash, f.hash)
				assertNoTransferData(t, state)
				f.tf.mustRun("plan", "-no-color", "-detailed-exitcode")
				f.checkCounts(1, 1, 1, 1)
			})
		}
	}
}

func TestTerraformCatalogContentDeletionAndTakeover(t *testing.T) {
	f := newPublicationFixture(t, templateKind, "local")
	f.mu.Lock()
	f.item["status"], f.item["contentHash"], f.item["files"] = "active", twoFilesHashV2, []any{text.manifest(), script.manifest()}
	f.mu.Unlock()
	f.configure(nil, "")
	f.tf.mustRun("import", "-no-color", "scion_template.example", "global/"+templateID)
	f.configure([]fixtureContentFile{text}, "")
	f.tf.mustFail("content ownership requires content_takeover_hash", "apply", "-no-color", "-auto-approve")
	f.checkCounts(0, 0, 0, 0)
	f.configure([]fixtureContentFile{text, script}, twoFilesHashV2)
	f.tf.mustRun("apply", "-no-color", "-auto-approve")
	f.checkCounts(0, 0, 0, 0)
	f.configure([]fixtureContentFile{text}, "")
	output, err := f.tf.run("plan", "-no-color", "-detailed-exitcode", "-out=plan")
	if err == nil || !strings.Contains(output, `- path = "z.sh" -> null`) {
		t.Fatalf("plan did not show a file deletion:\n%s", output)
	}
	f.tf.mustRun("apply", "-no-color", "plan")
	state := f.tf.mustRun("show", "-json")
	if strings.Contains(state, script.path) {
		t.Fatal("deleted file remains in Terraform state")
	}
	assertCatalogState(t, state, contentHashV2)
	f.configure(nil, "")
	f.tf.mustRun("apply", "-no-color", "-auto-approve")
	assertCatalogState(t, f.tf.mustRun("show", "-json"), `"managed_manifest":null`, contentHashV2, fileHash)
	f.configure([]fixtureContentFile{text}, "")
	f.tf.mustFail("content ownership requires content_takeover_hash", "apply", "-no-color", "-auto-approve")
	f.checkCounts(0, 1, 1, 1)
}

func TestTerraformCatalogPublicationFailures(t *testing.T) {
	for _, tc := range []struct {
		failure, mode         string
		kind                  catalogKind
		stages, finalizations int
		diagnostics           []string
	}{
		{"upload", "local", templateKind, 0, 0, []string{"request catalog upload", "HTTP 400 (validation_error)", "request ID fixture-upload"}},
		{"hash", "local", templateKind, 1, 1, []string{"rejected the catalog manifest or staged file hashes", "HTTP 400 (validation_error)", "request ID fixture-finalize"}},
		{"expiry", "object", templateKind, 0, 0, []string{"catalog upload URL expired"}},
		{"expired-signature", "object", templateKind, 0, 0, []string{"catalog upload URL expired"}},
		{"conflict", "local", templateKind, 1, 1, []string{"HTTP 409 (template_conflict)", "request ID fixture-finalize"}},
		{"conflict", "object", harnessConfigKind, 1, 1, []string{"HTTP 409 (harness_config_conflict)", "request ID fixture-finalize"}},
		{"concurrent", "local", harnessConfigKind, 1, 0, []string{"catalog entry changed during staging"}},
		{"header", "object", harnessConfigKind, 0, 0, []string{"invalid catalog upload target"}},
		{"wrong-object", "object", templateKind, 0, 0, []string{"invalid catalog upload target"}},
		{"wrong-host", "object", templateKind, 0, 0, []string{"invalid catalog upload target"}},
		{"http-foreign", "local", templateKind, 0, 0, []string{"invalid catalog upload target"}},
		{"http-port-80", "local", templateKind, 0, 0, []string{"invalid catalog upload target"}},
		{"http-object", "object", templateKind, 0, 0, []string{"invalid catalog upload target"}},
		{"redirect", "local", templateKind, 1, 0, []string{"stage catalog file on the Hub", "HTTP 307", "redirect refused"}},
		{"redirect", "object", harnessConfigKind, 1, 0, []string{"object storage rejected catalog staging (HTTP 307"}},
		{"storage", "object", harnessConfigKind, 1, 0, []string{"object storage rejected catalog staging (HTTP 400"}},
		{"readback", "object", harnessConfigKind, 1, 1, []string{"cannot verify the scoped active catalog manifest", "HTTP 403 (forbidden)", "request ID fixture-readback"}},
		{"lost-before-commit", "object", harnessConfigKind, 1, 1, []string{"cannot verify the scoped active catalog manifest", "could not complete the HTTPS exchange"}},
	} {
		t.Run(tc.kind.typeName()+"/"+tc.failure+"/"+tc.mode, func(t *testing.T) {
			f := newPublicationFixture(t, tc.kind, tc.mode)
			f.mu.Lock()
			f.failure = tc.failure
			f.mu.Unlock()
			f.configure([]fixtureContentFile{text}, "")
			output, err := f.tf.run("apply", "-no-color", "-auto-approve")
			if err == nil {
				t.Fatal("expected publication failure")
			}
			detail := strings.Join(strings.Fields(output), " ")
			for _, diagnostic := range append(tc.diagnostics, "in global scope:") {
				if !strings.Contains(detail, diagnostic) {
					t.Errorf("publication failure lacks %q", diagnostic)
				}
			}
			assertNoTransferData(t, output)
			assertCatalogState(t, f.tf.mustRun("show", "-json"), `"content_published":false`)
			f.checkCounts(1, 1, tc.stages, tc.finalizations)
		})
	}
}

func TestCatalogHTTPReceiptRequiresHubLocalStaging(t *testing.T) {
	const object = "hubs/fixture/templates/global/example." + templateID
	const hub = "http://hub.invalid"
	const route = "/api/v1/templates/" + templateID + "/files/"
	const query = "?uploadId=" + contentUploadID
	const rawPath = "nested/ space%.txt"
	const escapedPath = "nested/%20space%25.txt"
	now := time.Now().UTC()
	item := catalogItem{StoragePath: object, StorageBucket: storageBucket, Layout: "blobs"}
	id := catalogID{catalogScope{"global", ""}, templateID}
	file := manifestFile{Path: rawPath}
	localHeaders := map[string]string{"Content-Type": "application/octet-stream"}
	for _, tt := range []struct {
		name, hubAuthority, target string
		headers                    map[string]string
		accept                     bool
	}{
		{"literal path", "hub.invalid", hub + route + rawPath + query, localHeaders, true},
		{"escaped path", "hub.invalid", hub + route + escapedPath + query, localHeaders, true},
		{"explicit nondefault port", "127.0.0.1:42123", "http://127.0.0.1:42123" + route + rawPath + query, localHeaders, true},
		{"explicit port 80", "hub.invalid", hub + ":80" + route + escapedPath + query, localHeaders, false},
		{"foreign host", "hub.invalid", "http://foreign.invalid" + route + escapedPath + query, localHeaders, false},
		{"unexpected header", "hub.invalid", hub + route + escapedPath + query, map[string]string{"Authorization": "unexpected"}, false},
		{"escaped separator", "hub.invalid", hub + route + "nested%2f%20space%25.txt" + query, localHeaders, false},
		{"userinfo", "hub.invalid", "http://user@hub.invalid" + route + escapedPath + query, localHeaders, false},
		{"fragment", "hub.invalid", hub + route + escapedPath + query + "#fragment", localHeaders, false},
		{"wrong path", "hub.invalid", hub + route + "other/" + escapedPath + query, localHeaders, false},
		{"extra query", "hub.invalid", hub + route + escapedPath + query + "&other=1", localHeaders, false},
		{"signed object", "hub.invalid", "http://storage.googleapis.com/" + storageBucket + "/" + object + ".staging/" +
			contentUploadID + "/" + escapedPath + "?" + storageQuery(now), nil, false},
	} {
		t.Run(tt.name, func(t *testing.T) {
			receipt := uploadReceipt{ID: contentUploadID, URLs: []uploadURL{{
				Path: file.Path, URL: tt.target, Method: http.MethodPut, Headers: tt.headers, Expires: now.Add(time.Minute),
			}}}
			targets, err := receipt.targets("https://"+tt.hubAuthority+"/api/v1", "templates", id, item, []manifestFile{file})
			if !tt.accept {
				if !errors.Is(err, errInvalidCatalogTarget) {
					t.Fatalf("expected invalid catalog upload target, got %v", err)
				}
			} else if target, ok := targets[file.Path]; err != nil || !ok || target.remote != nil {
				t.Fatalf("expected local catalog upload target, got %v", err)
			}
		})
	}
}

func TestCatalogGCSUsesVerifiedStorageMetadata(t *testing.T) {
	tests := []struct {
		name, collection, layout, stored, expected string
		id                                         catalogID
		ok                                         bool
	}{
		{
			"renamed blob", "templates", "blobs",
			"hubs/fixture/templates/groves/" + projectID + "/original." + templateID,
			"hubs/fixture/templates/groves/" + projectID + "/original." + templateID,
			catalogID{catalogScope{"project", projectID}, templateID}, true,
		},
		{
			"legacy clone migration", "harness-configs", "",
			"harness-configs/users/" + userID + "/original/" + harnessID,
			"harness-configs/users/" + userID + "/renamed." + harnessID,
			catalogID{catalogScope{"user", userID}, harnessID}, true,
		},
		{
			"foreign scope metadata", "templates", "blobs",
			"templates/groves/" + otherID + "/original." + templateID,
			"templates/groves/" + otherID + "/original." + templateID,
			catalogID{catalogScope{"project", projectID}, templateID}, false,
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			now := time.Now().UTC()
			item := catalogItem{
				metadataFields: metadataFields{Slug: "renamed"},
				StoragePath:    tc.stored,
				StorageBucket:  storageBucket,
				Layout:         tc.layout,
			}
			file := manifestFile{Path: "file.txt"}
			receipt := uploadReceipt{ID: contentUploadID, URLs: []uploadURL{{
				Path: file.Path, Method: http.MethodPut, Expires: now.Add(time.Minute),
				URL: storageOrigin + "/" + storageBucket + "/" + tc.expected + ".staging/" + contentUploadID + "/" + file.Path + "?" + storageQuery(now),
			}}}
			targets, err := receipt.targets("https://hub.invalid/api/v1", tc.collection, tc.id, item, []manifestFile{file})
			if accepted := err == nil && targets[file.Path].remote != nil; accepted != tc.ok {
				t.Fatalf("signed target acceptance = %t, want %t: %v", accepted, tc.ok, err)
			}
		})
	}
}

func TestTerraformCatalogPartialCreateResumesWithoutNewParent(t *testing.T) {
	f := newPublicationFixture(t, templateKind, "local")
	f.mu.Lock()
	f.failure = "hash"
	f.mu.Unlock()
	f.configure([]fixtureContentFile{text}, "")
	f.tf.mustFail("Terraform retained global/"+templateID, "apply", "-no-color", "-auto-approve")
	f.tf.mustFail("Incomplete Catalog Content Creation", "apply", "-no-color", "-auto-approve")
	config := filepath.Join(f.tf.dir, "main.tf")
	saved, err := os.ReadFile(config)
	if err != nil {
		t.Fatal(err)
	}
	withReplacement := strings.TrimSuffix(string(saved), "}\n") + "  lifecycle { create_before_destroy = true }\n}\n"
	writeFixture(t, config, withReplacement)
	f.tf.mustFail("HTTP 409 (conflict)", "apply", "-no-color", "-auto-approve")
	writeFixture(t, config, string(saved))
	f.checkCounts(1, 1, 1, 1)
	f.mu.Lock()
	f.failure = ""
	f.mu.Unlock()
	f.tf.mustRun("untaint", "-no-color", "scion_template.example")
	f.tf.mustRun("apply", "-no-color", "-auto-approve")
	assertCatalogState(t, f.tf.mustRun("show", "-json"), `"content_published":true`, templateID)
	f.checkCounts(1, 2, 2, 2)
}

func TestTerraformCatalogSavedPlanRejectsChangedSource(t *testing.T) {
	f := newPublicationFixture(t, templateKind, "local")
	f.configure([]fixtureContentFile{text}, "")
	f.tf.mustRun("plan", "-no-color", "-out=plan")
	writeFixture(t, filepath.Join(f.tf.dir, "source-0"), "new content\n")
	output, err := f.tf.run("apply", "-no-color", "plan")
	if err == nil || (!strings.Contains(output, "Catalog Content Changed Since Planning") && !strings.Contains(output, ".managed_manifest[0].hash")) {
		t.Fatalf("changed file did not invalidate the saved plan: %v\n%s", err, output)
	}
	f.checkCounts(0, 0, 0, 0)
}
