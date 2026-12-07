package project

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"

	"github.com/Mumme-IT/scion-terraform-provider/internal/hub"
	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/resource"
)

func (r *projectResource) Delete(ctx context.Context, req resource.DeleteRequest, resp *resource.DeleteResponse) {
	var state projectState
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() || !requireClient(r.client, &resp.Diagnostics) {
		return
	}
	id := state.ID.ValueString()
	if !state.RecoveryStatus.IsNull() {
		resp.Diagnostics.AddError("Scion project deletion blocked",
			fmt.Sprintf("Project %s needs operator verification. Verify the project and any remaining storage independently before changing state. Import the verified UUID again if the project still exists and should be managed.", id))
		return
	}
	binding := r.bindProject(ctx, id, &state.projectBinding, &resp.Diagnostics)
	if resp.Diagnostics.HasError() {
		return
	}
	if _, err := readProject(ctx, r.client, id); err != nil {
		resp.Diagnostics.AddError("Cannot confirm Scion project for deletion",
			fmt.Sprintf("Read project %s: %s. Verify whether the project exists and whether the credential can still read it.", id, err))
		return
	}

	var result struct {
		StorageKept []struct {
			Code string `json:"code"`
		} `json:"storageKept"`
	}
	res, err := r.client.Do(ctx, hub.Request{Method: http.MethodDelete, Segments: []string{"projects", id}}, &result)
	switch res.StatusCode {
	case http.StatusNoContent:
		// The Hub client attempts JSON decoding when given a target. A 204
		// from the pinned handler confirms the cascade and has no body.
		resp.State.RemoveResource(ctx)
		return
	case http.StatusOK:
		if err == nil && len(result.StorageKept) != 0 {
			var kinds []string
			for _, item := range result.StorageKept {
				switch item.Code {
				case "shared-project-storage", "runtime-broker-project-directory":
					kinds = append(kinds, item.Code)
				case "":
					err = errors.New("the HTTP 200 response contained a storageKept item without a code")
				default:
					kinds = append(kinds, "unrecognized storage category")
				}
			}
			if err == nil {
				resp.Diagnostics.AddWarning("Scion project deleted with storage kept",
					fmt.Sprintf("Project %s was deleted. Scion kept: %s. Check remaining storage with the Hub or broker operator.", id, strings.Join(kinds, ", ")))
				resp.State.RemoveResource(ctx)
				return
			}
		}
		if err == nil {
			err = errors.New("the HTTP 200 response did not contain a storageKept report")
		}
	default:
		if err == nil {
			err = fmt.Errorf("unexpected Hub HTTP %d; expected 204 or a 200 storageKept report", res.StatusCode)
		}
	}

	// Authorization or validation failures occur before the cascade. For an
	// ambiguous response, leave a guard in state and only probe by reading.
	switch res.StatusCode {
	case http.StatusBadRequest, http.StatusUnauthorized, http.StatusForbidden, http.StatusConflict, http.StatusUnprocessableEntity:
		resp.Diagnostics.AddError("Scion project deletion rejected", fmt.Sprintf("Delete project %s: %s.", id, err))
		return
	}
	resp.Diagnostics.Append(resp.State.SetAttribute(ctx, path.Root("recovery_status"), unconfirmedDelete)...)
	resp.Diagnostics.Append(resp.State.SetAttribute(ctx, path.Root("principal_fingerprint"), binding.Principal)...)
	detail := "The project is still visible, but the cascade outcome is unconfirmed."
	if _, readErr := readProject(ctx, r.client, id); readErr != nil {
		detail = fmt.Sprintf("Read-back did not confirm the project or definitive absence: %s.", readErr)
	}
	resp.Diagnostics.AddError("Scion project deletion outcome unconfirmed",
		fmt.Sprintf("Delete project %s: %s. %s Verify the Hub database and remaining storage independently before changing state.", id, err, detail))
}
