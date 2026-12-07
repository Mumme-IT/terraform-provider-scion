package provider

import (
	"context"

	"github.com/Mumme-IT/scion-terraform-provider/internal/provider/lookups"
	"github.com/Mumme-IT/scion-terraform-provider/internal/provider/preset"
	"github.com/Mumme-IT/scion-terraform-provider/internal/provider/triggeraction"
	"github.com/hashicorp/terraform-plugin-framework/action"
	"github.com/hashicorp/terraform-plugin-framework/datasource"
	"github.com/hashicorp/terraform-plugin-framework/resource"
)

// Register feature constructors here. Configure passes a *hub.Client as
// ProviderData to data sources, resources, and actions.

func (*scionProvider) DataSources(context.Context) []func() datasource.DataSource {
	return []func() datasource.DataSource{
		lookups.NewProject,
		lookups.NewProjectGitHub,
		lookups.NewProjectGitHubTriggerSettings,
		lookups.NewTemplate,
		preset.NewDataSource,
	}
}

func (*scionProvider) Resources(context.Context) []func() resource.Resource {
	return nil
}

func (*scionProvider) Actions(context.Context) []func() action.Action {
	return []func() action.Action{
		triggeraction.NewPause,
		triggeraction.NewResume,
	}
}
