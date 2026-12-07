// This fixture registers only trigger actions and connects to a local HTTPS test Hub.
package main

import (
	"context"
	"crypto/x509"
	"log"
	"os"

	"github.com/Mumme-IT/scion-terraform-provider/internal/hub"
	"github.com/Mumme-IT/scion-terraform-provider/internal/provider/triggeraction"
	"github.com/hashicorp/terraform-plugin-framework/action"
	"github.com/hashicorp/terraform-plugin-framework/datasource"
	"github.com/hashicorp/terraform-plugin-framework/provider"
	"github.com/hashicorp/terraform-plugin-framework/providerserver"
	"github.com/hashicorp/terraform-plugin-framework/resource"
)

const address = "registry.terraform.io/mumme-it/scion"

func main() {
	pem, err := os.ReadFile(os.Getenv("SCION_ACTION_FIXTURE_CA"))
	if err != nil {
		log.Fatal("cannot read the fixture CA")
	}
	roots := x509.NewCertPool()
	if !roots.AppendCertsFromPEM(pem) {
		log.Fatal("invalid fixture CA")
	}
	client, err := hub.NewWithRootCAs(os.Getenv("SCION_ACTION_FIXTURE_URL"), os.Getenv("SCION_ACTION_FIXTURE_TOKEN"), roots)
	if err != nil {
		log.Fatal("cannot construct the fixture Hub client")
	}
	err = providerserver.Serve(context.Background(), func() provider.Provider {
		return fixtureProvider{client: client}
	}, providerserver.ServeOpts{Address: address, ProtocolVersion: 6})
	if err != nil {
		log.Fatal(err)
	}
}

type fixtureProvider struct {
	client *hub.Client
}

var _ provider.ProviderWithActions = fixtureProvider{}

func (fixtureProvider) Metadata(_ context.Context, _ provider.MetadataRequest, resp *provider.MetadataResponse) {
	resp.TypeName = "scion"
	resp.Version = "0.0.1"
}

func (fixtureProvider) Schema(context.Context, provider.SchemaRequest, *provider.SchemaResponse) {}

func (p fixtureProvider) Configure(_ context.Context, _ provider.ConfigureRequest, resp *provider.ConfigureResponse) {
	resp.ActionData = p.client
}

func (fixtureProvider) Resources(context.Context) []func() resource.Resource       { return nil }
func (fixtureProvider) DataSources(context.Context) []func() datasource.DataSource { return nil }

func (fixtureProvider) Actions(context.Context) []func() action.Action {
	return []func() action.Action{triggeraction.NewPause, triggeraction.NewResume}
}
