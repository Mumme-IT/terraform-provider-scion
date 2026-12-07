package catalog

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"encoding/pem"
	"fmt"
	"io"
	"math/big"
	"net"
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
	contentUploadID  = "30000000-0000-4000-8000-000000000001"
	fileBody         = "hello\n"
	fileHash         = "sha256:5891b5b522d5df086d0ff0b110fbd9d21bb4fc7163af34d08286a2e846f6be03"
	contentHashV1    = "sha256:b48866e42dfee8c6a812516b4aff622544b5781ee28edeaea089f577747c1dab"
	contentHashV2    = "sha256:30ea7f56dc2cffd3ac1e744a7f5278ffa691ddac27c7d68f82d638017cad515f"
	twoFilesHashV2   = "sha256:c598cd66ca3d90b8f6fb017c69a5668ebdfd2161e8be2e81f6094662cd692057"
	storageSignature = "fixture-secret-signature"
	upstreamError    = "fixture-upstream-raw-error"
)

type fixtureContentFile struct {
	path, body, hash, mode string
}

var text = fixtureContentFile{"nested/file.txt", fileBody, fileHash, "0644"}
var script = fixtureContentFile{"z.sh", "#!/bin/sh\n", "sha256:a8076d3d28d21e02012b20eaf7dbf75409a6277134439025f282e368e3305abf", "0755"}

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
	storagePath := "/catalog/example." + id + ".staging/" + contentUploadID + "/"
	var object *httptest.Server
	if mode == "object" {
		object = contentStorageServer(t, func(w http.ResponseWriter, r *http.Request) {
			f.mu.Lock()
			defer f.mu.Unlock()
			for _, name := range []string{"Authorization", "Proxy-Authorization", "Cookie", "Referer"} {
				if r.Header.Get(name) != "" {
					t.Errorf("object staging received %s", name)
				}
			}
			if r.Method != http.MethodPut || !strings.HasPrefix(r.URL.Path, storagePath) ||
				r.URL.Query().Get("X-Goog-Signature") != storageSignature {
				t.Error("object staging request does not match signed upload receipt")
			}
			f.stage(t, w, r, strings.TrimPrefix(r.URL.Path, storagePath))
		})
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
			fixtureJSON(t, w, http.StatusOK, f.item)
		case r.Method == http.MethodPost && r.URL.Path == parent+"/upload":
			f.counts["upload"]++
			clear(f.staged)
			var requested, targets []any
			for _, file := range f.files {
				requested = append(requested, file.transfer())
				expires := time.Now().Add(time.Minute)
				headers := map[string]string{"Content-Type": "application/octet-stream"}
				target := "https://" + r.Host + parent + "/files/" + file.path + "?uploadId=" + contentUploadID
				if object != nil {
					objectTarget := url.URL{Path: storagePath + file.path, RawQuery: storageQuery()}
					target = object.URL + objectTarget.String()
					headers = map[string]string{}
				}
				if f.failure == "expiry" {
					expires = time.Now().Add(-time.Minute)
				}
				if f.failure == "header" {
					headers["Authorization"] = "Bearer " + fixtureToken
				}
				if f.failure == "wrong-object" {
					target = strings.Replace(target, id+".staging", otherID+".staging", 1)
				}
				targets = append(targets, map[string]any{"path": file.path, "method": "PUT", "expires": expires, "url": target, "headers": headers})
			}
			fixtureBody(t, r, map[string]any{"files": requested})
			fixtureJSON(t, w, http.StatusOK, map[string]any{"uploadId": contentUploadID, "uploadUrls": targets})
		case r.Method == http.MethodPut && strings.HasPrefix(r.URL.Path, parent+"/files/"):
			if object != nil || r.URL.RawQuery != "uploadId="+contentUploadID || r.Header.Get("Content-Type") != "application/octet-stream" {
				t.Error("invalid local staging request")
			}
			f.stage(t, w, r, strings.TrimPrefix(r.URL.Path, parent+"/files/"))
		case r.Method == http.MethodPost && r.URL.Path == parent+"/finalize":
			f.counts["finalize"]++
			f.finalize(t, w, r)
		default:
			t.Errorf("unexpected catalog request: %s %s", r.Method, r.URL.Path)
			w.WriteHeader(http.StatusBadRequest)
		}
	})
	f.tf = newTerraformFixture(t, server)
	if object != nil {
		certFile := filepath.Join(f.tf.dir, "storage.pem")
		cert := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: object.Certificate().Raw})
		writeFixture(t, certFile, string(cert))
		f.tf.environment = append(f.tf.environment, "SSL_CERT_FILE="+certFile)
	}
	return f
}

func contentStorageServer(t *testing.T, handler http.HandlerFunc) *httptest.Server {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	cert := &x509.Certificate{
		SerialNumber: big.NewInt(1), NotBefore: time.Now().Add(-time.Minute), NotAfter: time.Now().Add(time.Hour),
		IPAddresses: []net.IP{net.IPv4(127, 0, 0, 1), net.IPv6loopback},
	}
	raw, err := x509.CreateCertificate(rand.Reader, cert, cert, key.Public(), key)
	if err != nil {
		t.Fatal(err)
	}
	server := httptest.NewUnstartedServer(handler)
	server.TLS = &tls.Config{Certificates: []tls.Certificate{{Certificate: [][]byte{raw}, PrivateKey: key}}}
	server.StartTLS()
	t.Cleanup(server.Close)
	return server
}

func storageQuery() string {
	return url.Values{
		"X-Goog-Algorithm": {"GOOG4-RSA-SHA256"}, "X-Goog-Credential": {"fixture-storage"},
		"X-Goog-Date": {"20261207T120000Z"}, "X-Goog-Expires": {"60"},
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
		w.Header().Set("Location", r.URL.Path+"-redirect?"+storageQuery())
		w.WriteHeader(http.StatusTemporaryRedirect)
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
	for _, private := range []string{`hello\n`, contentUploadID, storageSignature, upstreamError, fixtureToken, "X-Goog-Signature", "?uploadId="} {
		if strings.Contains(output, private) {
			t.Error("Terraform output contains upload data")
		}
	}
}

func TestTerraformPublishCatalogContent(t *testing.T) {
	for _, kind := range []catalogKind{templateKind, harnessConfigKind} {
		for _, mode := range []string{"local", "object"} {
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
		failure, mode, diagnostic string
		kind                      catalogKind
		stages, finalizations     int
	}{
		{"hash", "local", "rejected the catalog manifest or staged file hashes", templateKind, 1, 1},
		{"expiry", "object", "catalog upload URL expired", templateKind, 0, 0},
		{"conflict", "local", "template_conflict", templateKind, 1, 1},
		{"conflict", "object", "harness_config_conflict", harnessConfigKind, 1, 1},
		{"concurrent", "local", "catalog entry changed during staging", harnessConfigKind, 1, 0},
		{"header", "object", "invalid catalog upload target", harnessConfigKind, 0, 0},
		{"wrong-object", "object", "invalid catalog upload target", templateKind, 0, 0},
		{"redirect", "local", "Hub rejected catalog staging (HTTP 307)", templateKind, 1, 0},
		{"redirect", "object", "object storage rejected catalog staging (HTTP 307)", harnessConfigKind, 1, 0},
		{"lost-before-commit", "object", "cannot verify the scoped active catalog manifest", harnessConfigKind, 1, 1},
	} {
		t.Run(tc.kind.typeName()+"/"+tc.failure+"/"+tc.mode, func(t *testing.T) {
			f := newPublicationFixture(t, tc.kind, tc.mode)
			f.mu.Lock()
			f.failure = tc.failure
			f.mu.Unlock()
			f.configure([]fixtureContentFile{text}, "")
			output, err := f.tf.run("apply", "-no-color", "-auto-approve")
			if err == nil || !strings.Contains(strings.Join(strings.Fields(output), " "), tc.diagnostic) {
				t.Fatalf("expected failure containing %q, got %v\n%s", tc.diagnostic, err, output)
			}
			assertNoTransferData(t, output)
			assertCatalogState(t, f.tf.mustRun("show", "-json"), `"content_published":false`)
			f.checkCounts(1, 1, tc.stages, tc.finalizations)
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
	f.tf.mustFail("Hub rejected catalog creation (HTTP 409)", "apply", "-no-color", "-auto-approve")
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
