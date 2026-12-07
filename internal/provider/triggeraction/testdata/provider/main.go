// This fixture serves trigger actions against files in an isolated test directory.
package main

import (
	"context"
	"errors"
	"log"
	"os"
	"path/filepath"

	"github.com/Mumme-IT/scion-terraform-provider/internal/provider/triggeraction"
	"github.com/hashicorp/terraform-plugin-framework/action"
	"github.com/hashicorp/terraform-plugin-framework/datasource"
	"github.com/hashicorp/terraform-plugin-framework/provider"
	"github.com/hashicorp/terraform-plugin-framework/providerserver"
	"github.com/hashicorp/terraform-plugin-framework/resource"
)

const address = "registry.terraform.io/mumme-it/scion"

func main() {
	dir := os.Getenv("SCION_ACTION_FIXTURE_DIR")
	if dir == "" {
		log.Fatal("SCION_ACTION_FIXTURE_DIR is required")
	}
	err := providerserver.Serve(context.Background(), func() provider.Provider {
		return fixtureProvider{dir: dir, dropResponse: os.Getenv("SCION_ACTION_FIXTURE_DROP_RESPONSE") == "1"}
	}, providerserver.ServeOpts{Address: address, ProtocolVersion: 6})
	if err != nil {
		log.Fatal(err)
	}
}

type fixtureProvider struct {
	dir          string
	dropResponse bool
}

var _ provider.ProviderWithActions = fixtureProvider{}

func (fixtureProvider) Metadata(_ context.Context, _ provider.MetadataRequest, resp *provider.MetadataResponse) {
	resp.TypeName = "scion"
	resp.Version = "0.0.1"
}

func (fixtureProvider) Schema(context.Context, provider.SchemaRequest, *provider.SchemaResponse) {}

func (p fixtureProvider) Configure(_ context.Context, _ provider.ConfigureRequest, resp *provider.ConfigureResponse) {
	resp.ActionData = p
}

func (fixtureProvider) Resources(context.Context) []func() resource.Resource       { return nil }
func (fixtureProvider) DataSources(context.Context) []func() datasource.DataSource { return nil }

func (fixtureProvider) Actions(context.Context) []func() action.Action {
	return []func() action.Action{triggeraction.NewPause, triggeraction.NewResume}
}

func (p fixtureProvider) ReadTrigger(_ context.Context, projectID, triggerID string) (triggeraction.Result, error) {
	if err := p.record("read"); err != nil {
		return triggeraction.Result{}, err
	}
	status, err := os.ReadFile(filepath.Join(p.dir, "status"))
	return result(projectID, triggerID, string(status)), err
}

func (p fixtureProvider) TransitionTrigger(_ context.Context, projectID, triggerID string, transition triggeraction.Transition) (triggeraction.Result, error) {
	if err := p.record(string(transition)); err != nil {
		return triggeraction.Result{}, err
	}
	status := "paused"
	if transition == triggeraction.Resume {
		status = "active"
	}
	if err := os.WriteFile(filepath.Join(p.dir, "status"), []byte(status), 0o600); err != nil {
		return triggeraction.Result{}, err
	}
	if p.dropResponse {
		return triggeraction.Result{}, errors.New("fixture discarded the response after writing status")
	}
	return result(projectID, triggerID, status), nil
}

func (p fixtureProvider) record(operation string) error {
	file, err := os.OpenFile(filepath.Join(p.dir, "calls"), os.O_WRONLY|os.O_CREATE|os.O_APPEND, 0o600)
	if err != nil {
		return err
	}
	_, writeErr := file.WriteString(operation + "\n")
	return errors.Join(writeErr, file.Close())
}

func result(projectID, triggerID, status string) triggeraction.Result {
	revision := 3
	return triggeraction.Result{
		StatusCode: 200,
		ETag:       `"3"`,
		Trigger: triggeraction.Snapshot{
			ProjectID:             projectID,
			ID:                    triggerID,
			Status:                status,
			AuthorizationRevision: &revision,
		},
	}
}
