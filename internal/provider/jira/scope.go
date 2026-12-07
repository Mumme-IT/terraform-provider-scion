package jira

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"

	"github.com/hashicorp/terraform-plugin-framework/diag"
)

const scopeKey = "jira_scope_v1"

type resourceScope struct {
	Endpoint string `json:"endpoint"`
	User     string `json:"user"`
}

type privateReader interface {
	GetKey(context.Context, string) ([]byte, diag.Diagnostics)
}

type privateWriter interface {
	SetKey(context.Context, string, []byte) diag.Diagnostics
}

type actor struct {
	ID        string `json:"id"`
	Principal string `json:"principalKind"`
	Kind      string `json:"credentialKind"`
	Scope     string `json:"credentialScope"`
}

func (c clientData) currentScope(ctx context.Context, project string, write bool) (resourceScope, error) {
	var a actor
	if err := c.request(ctx, http.MethodGet, []string{"auth", "me"}, nil, &a, http.StatusOK); err != nil {
		return resourceScope{}, err
	}
	session := a.Principal == "user" && a.Kind == "interactive" && a.Scope == "hub"
	token := a.Principal == "user" && a.Kind == "uat" && (a.Scope == "hub" || (project != "" && a.Scope == "project:"+project))
	if !validUUID(a.ID) || (!session && !token) {
		return resourceScope{}, errors.New("The Hub did not confirm a supported user credential in the target Jira scope.")
	}
	if write && !session {
		return resourceScope{}, errors.New(sessionRequired)
	}
	return resourceScope{Endpoint: c.client.EndpointFingerprint(), User: a.ID}, nil
}

func (c clientData) checkScope(ctx context.Context, private privateReader, project string, write bool, d *diag.Diagnostics) (resourceScope, bool) {
	raw, diags := private.GetKey(ctx, scopeKey)
	d.Append(diags...)
	if d.HasError() {
		return resourceScope{}, false
	}
	var before resourceScope
	if len(raw) != 0 {
		if json.Unmarshal(raw, &before) != nil || before.Endpoint == "" || !validUUID(before.User) {
			d.AddError("Cannot read Jira state scope", "Restore the state or re-import the object into the correct scope.")
			return resourceScope{}, false
		}
		if before.Endpoint != c.client.EndpointFingerprint() {
			d.AddError("Jira Hub changed", "Use the same Hub API as the one recorded in this resource's state.")
			return resourceScope{}, false
		}
	}
	now, err := c.currentScope(ctx, project, write)
	if addError(d, "Cannot verify Jira caller", err) {
		return resourceScope{}, false
	}
	if before.User != "" && before.User != now.User {
		d.AddError("Jira caller changed", "Use the same Hub user as the one recorded in this resource's state.")
		return resourceScope{}, false
	}
	if len(raw) == 0 && write {
		d.AddError("Jira write scope is unverified", "Refresh or import this object in its authorized scope before applying.")
		return resourceScope{}, false
	}
	return now, true
}

func saveScope(ctx context.Context, private privateWriter, scope resourceScope, d *diag.Diagnostics) {
	raw, err := json.Marshal(scope)
	if err != nil {
		d.AddError("Cannot save Jira state scope", "The provider could not encode the verified Hub scope.")
		return
	}
	d.Append(private.SetKey(ctx, scopeKey, raw)...)
}
