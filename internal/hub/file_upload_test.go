package hub_test

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/Mumme-IT/scion-terraform-provider/internal/hub"
)

const (
	fileObjectID = "19836db1-5224-4247-a66b-72ad4bc8402f"
	fileUploadID = "934ef971-8910-4b24-ab68-e2db6298223b"
)

func TestPutFileWritesPinnedStagingRoutes(t *testing.T) {
	for _, tt := range []struct {
		collection, key, value, rawQuery string
	}{
		{"skills", "version", "1.2.3+build.7", "version=1.2.3%2Bbuild.7"},
		{"templates", "uploadId", fileUploadID, "uploadId=" + fileUploadID},
		{"harness-configs", "uploadId", fileUploadID, "uploadId=" + fileUploadID},
	} {
		t.Run(tt.collection, func(t *testing.T) {
			raw := []byte{0, 0xff, '\n', '"'}
			var written atomic.Int32
			server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				expected := "/scion/api/v1/" + tt.collection + "/" + fileObjectID + "/files/nested/space%20%25%23%3F%C3%A4"
				if r.Method != http.MethodPut || r.URL.EscapedPath() != expected || r.URL.RawQuery != tt.rawQuery {
					t.Error("did not send the pinned PUT route and query")
				}
				if r.Header.Get("Authorization") != "Bearer fixture-token" || r.Header.Get("Content-Type") != "application/octet-stream" {
					t.Error("missing the Hub Bearer token or binary content type")
				}
				body, err := io.ReadAll(r.Body)
				if err != nil || !bytes.Equal(body, raw) {
					t.Error("did not write the raw binary body")
				}
				written.Add(1)
				w.WriteHeader(http.StatusOK)
			}))
			defer server.Close()
			client := fixtureClient(t, server, "/scion")
			res, err := client.PutFile(t.Context(), []string{tt.collection, fileObjectID, "files", "nested", "space %#?ä"},
				url.Values{tt.key: {tt.value}}, raw)
			if err != nil || res.StatusCode != http.StatusOK || written.Load() != 1 {
				t.Fatalf("want one staged write, got HTTP %d: %v", res.StatusCode, err)
			}
		})
	}
}

func TestPutFileRejectsForeignRoutesAndQueries(t *testing.T) {
	server := httptest.NewTLSServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
		t.Error("invalid upload reached the Hub")
	}))
	defer server.Close()
	client := fixtureClient(t, server, "")
	good := []string{"skills", fileObjectID, "files", "SKILL.md"}
	version := url.Values{"version": {"1.2.3"}}
	for _, tt := range []struct {
		route []string
		query url.Values
	}{
		{[]string{"https://foreign.invalid", fileObjectID, "files", "SKILL.md"}, version},
		{[]string{"skills", "other-skill", "files", "SKILL.md"}, version},
		{[]string{"skills", fileObjectID, "finalize", "SKILL.md"}, version},
		{[]string{"skills", fileObjectID, "files"}, version},
		{[]string{"skills", fileObjectID, "files", "..", "SKILL.md"}, version},
		{[]string{"skills", fileObjectID, "files", "nested/SKILL.md"}, version},
		{[]string{"skills", fileObjectID, "files", `nested\SKILL.md`}, version},
		{good, nil},
		{good, url.Values{"version": {"1.2.3", "2.0.0"}}},
		{good, url.Values{"version": {"1.2.3"}, "private": {"query-secret"}}},
		{good, url.Values{"version": {"1.2.3/x"}}},
		{good, url.Values{"uploadId": {fileUploadID}}},
		{[]string{"templates", fileObjectID, "files", "file"}, version},
		{[]string{"harness-configs", fileObjectID, "files", "file"}, url.Values{"uploadId": {"query-secret"}}},
	} {
		res, err := client.PutFile(t.Context(), tt.route, tt.query, []byte("private-raw-body"))
		if err == nil || res.StatusCode != 0 || strings.Contains(err.Error(), "query-secret") {
			t.Fatalf("invalid route or query did not fail safely: HTTP %d, %v", res.StatusCode, err)
		}
	}
}

func TestPutFileRefusesRedirectAndRedactsHubResponse(t *testing.T) {
	foreign := httptest.NewTLSServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
		t.Error("PUT followed the redirect")
	}))
	defer foreign.Close()
	const revision = "1.2.3+private-query"
	const raw = "private-raw-body"
	var requests atomic.Int32
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch requests.Add(1) {
		case 1:
			http.Redirect(w, r, foreign.URL+"/upload?creds=fixture-token", http.StatusTemporaryRedirect)
			return
		case 2:
			http.Redirect(w, r, foreign.URL+"/upload?creds=fixture-token", http.StatusFound)
			return
		}
		w.Header().Set("X-Request-ID", raw)
		w.WriteHeader(http.StatusConflict)
		fmt.Fprintf(w, `{"error":{"code":%q,"message":%q}}`, "private_raw_body", foreign.URL+" "+r.URL.RawQuery+" "+raw)
	}))
	defer server.Close()
	client := fixtureClient(t, server, "")
	for _, status := range []int{http.StatusTemporaryRedirect, http.StatusFound, http.StatusConflict} {
		res, err := client.PutFile(t.Context(), []string{"skills", fileObjectID, "files", "SKILL.md"},
			url.Values{"version": {revision}}, []byte(raw))
		var apiErr *hub.APIError
		if !errors.As(err, &apiErr) || res.StatusCode != status || apiErr.StatusCode != status {
			t.Fatalf("want HTTP %d, got %+v and %v", status, res, err)
		}
		for _, secret := range []string{foreign.URL, revision, raw, "fixture-token", "private_raw_body", "version="} {
			if strings.Contains(fmt.Sprintf("%+v %v", res, err), secret) {
				t.Fatal("PUT diagnostic exposed transfer data")
			}
		}
	}
	if requests.Load() != 3 {
		t.Fatal("PUT was repeated")
	}
}

func TestPutFileDoesNotReplayAfterResponseLoss(t *testing.T) {
	for _, tc := range []struct {
		name string
		data []byte
	}{
		{"empty file", nil},
		{"binary file", []byte{0, 0xff}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var writes atomic.Int32
			server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				body, err := io.ReadAll(r.Body)
				if err != nil || !bytes.Equal(body, tc.data) {
					t.Error("did not receive the exact raw body")
				}
				if writes.Add(1) != 2 {
					w.WriteHeader(http.StatusOK)
					return
				}
				conn, _, err := http.NewResponseController(w).Hijack()
				if err != nil {
					t.Error("could not simulate a lost Hub response")
					return
				}
				_ = conn.Close()
			}))
			defer server.Close()
			client := fixtureClient(t, server, "")
			route := []string{"skills", fileObjectID, "files", "file"}
			query := url.Values{"version": {"1.2.3"}}
			if _, err := client.PutFile(t.Context(), route, query, tc.data); err != nil {
				t.Fatal(err)
			}
			res, err := client.PutFile(t.Context(), route, query, tc.data)
			if err == nil || res.StatusCode != 0 || writes.Load() != 2 {
				t.Fatalf("want safe transport error without replay, got %d writes and HTTP %d: %v", writes.Load(), res.StatusCode, err)
			}
		})
	}
}
