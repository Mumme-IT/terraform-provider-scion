package serviceaccount

import (
	"context"
	"net/http"
	"slices"
	"strings"
	"testing"
)

func TestImportUsesCanonicalScopeAndUUID(t *testing.T) {
	tests := []struct {
		id       string
		itemPath string
	}{
		{"hub/" + fixtureUserSA, fixtureFlat + "/" + fixtureUserSA},
		{"user/" + fixtureUser + "/" + fixtureUserSA, fixtureFlat + "/" + fixtureUserSA},
		{"project/" + fixtureProject + "/" + fixtureUserSA, fixtureNested + "/" + fixtureUserSA},
		{"project/" + fixtureProject + "__slug/" + fixtureUserSA, ""},
		{"hub/" + fixtureProject + "/" + fixtureUserSA, ""},
		{"broker/" + fixtureProject + "/" + fixtureUserSA, ""},
		{"user/" + fixtureUserSA, ""},
		{"hub/%30" + fixtureUserSA[1:], ""},
		{"hub/" + fixtureUserSA + "%2Fverify", ""},
		{"hub/00000000-0000-0000-0000-00000000000A", ""},
		{fixtureUserSA, ""},
	}
	for _, step := range tests {
		t.Run(step.id, func(t *testing.T) {
			got, err := parseImportID(step.id)
			if step.itemPath == "" {
				if err == nil {
					t.Fatal("invalid import ID accepted")
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if got.String() != step.id || "/api/v1/"+strings.Join(got.itemRoute(), "/") != step.itemPath {
				t.Fatalf("import ID or route does not round trip: %+v", got)
			}
		})
	}
}

func TestRegistrationAbsenceRequiresSameAuthorizedScope(t *testing.T) {
	const notFound = "GCP Service Account not found"
	tests := []struct {
		name        string
		target      locator
		itemCode    string
		listStatus  int
		listPayload any
		wantAbsent  bool
	}{
		{
			name:     "project item and complete project list",
			target:   locator{scope: projectScope, scopeID: fixtureProject, id: fixtureUserSA},
			itemCode: "not_found", listStatus: http.StatusOK, listPayload: map[string]any{"items": []registration{}},
			wantAbsent: true,
		},
		{
			name:     "parent project not found",
			target:   locator{scope: projectScope, scopeID: fixtureProject, id: fixtureUserSA},
			itemCode: "not_found", listStatus: http.StatusNotFound, listPayload: map[string]any{"error": map[string]string{"code": "not_found", "message": "Project not found"}},
		},
		{
			name:     "list has no completeness evidence",
			target:   locator{scope: projectScope, scopeID: fixtureProject, id: fixtureUserSA},
			itemCode: "not_found", listStatus: http.StatusOK, listPayload: map[string]any{"items": []registration{}, "nextCursor": "partial"},
		},
		{
			name:     "list entries not returned",
			target:   locator{scope: projectScope, scopeID: fixtureProject, id: fixtureUserSA},
			itemCode: "not_found", listStatus: http.StatusOK, listPayload: map[string]any{},
		},
		{
			name:     "scoped list contains a hub registration",
			target:   locator{scope: projectScope, scopeID: fixtureProject, id: fixtureUserSA},
			itemCode: "not_found", listStatus: http.StatusOK,
			listPayload: map[string]any{"items": []registration{fixtureRegistration(locator{scope: hubScope, id: fixtureProject})}},
		},
		{
			name:     "other 404 does not trigger a list",
			target:   locator{scope: projectScope, scopeID: fixtureProject, id: fixtureUserSA},
			itemCode: "route_not_found",
		},
		{
			name:     "masked user denial has no independent absence evidence",
			target:   locator{scope: userScope, scopeID: fixtureUser, id: fixtureUserSA},
			itemCode: "not_found",
		},
	}
	for _, step := range tests {
		t.Run(step.name, func(t *testing.T) {
			f := setupFixtureHub(t)
			f.mu.Lock()
			f.override = func(w http.ResponseWriter, r *http.Request) bool {
				if r.URL.Path == fixtureFlat+"/"+fixtureUserSA || r.URL.Path == fixtureNested+"/"+fixtureUserSA {
					writeFixtureError(w, http.StatusNotFound, step.itemCode, notFound)
					return true
				}
				if step.listStatus != 0 && r.URL.Path == fixtureNested {
					writeFixtureJSON(w, step.listStatus, step.listPayload)
					return true
				}
				return false
			}
			f.mu.Unlock()
			client := f.client()
			ctx := context.Background()
			if _, err := readCaller(ctx, client, step.target, fixtureUser); err != nil {
				t.Fatal(err)
			}
			_, absent, err := readCurrent(ctx, client, step.target)
			if absent != step.wantAbsent || (err == nil) != step.wantAbsent {
				t.Fatalf("absence=%v, error=%v", absent, err)
			}
			wantRoute := fixtureNested
			if step.target.scope == userScope {
				wantRoute = fixtureFlat
			}
			want := []string{"GET /api/v1/auth/me", "GET " + wantRoute + "/" + fixtureUserSA}
			if step.listStatus != 0 {
				want = append(want, "GET "+fixtureNested)
			}
			f.mu.Lock()
			got := slices.Clone(f.requests)
			f.mu.Unlock()
			if !slices.Equal(got, want) {
				t.Fatalf("observed %v, want %v", got, want)
			}
		})
	}
}

func TestRegistrationUserBindingRejectsAnAliasWithADifferentUser(t *testing.T) {
	f := setupFixtureHub(t)
	client := f.client()
	for _, check := range []struct {
		target locator
		prior  string
	}{
		{locator{scope: userScope, scopeID: fixtureProject, id: fixtureUserSA}, ""},
		{locator{scope: hubScope, id: fixtureUserSA}, fixtureProject},
	} {
		if _, err := readCaller(context.Background(), client, check.target, check.prior); err == nil {
			t.Fatal("a different authenticated user was accepted")
		}
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if !slices.Equal(f.requests, []string{"GET /api/v1/auth/me", "GET /api/v1/auth/me"}) {
		t.Fatalf("user binding failure reached a registration endpoint: %v", f.requests)
	}
}
