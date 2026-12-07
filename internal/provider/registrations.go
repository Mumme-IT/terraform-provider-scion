package provider

import (
	"context"

	"github.com/Mumme-IT/scion-terraform-provider/internal/provider/experiments"
	"github.com/Mumme-IT/scion-terraform-provider/internal/provider/githubapp"
	"github.com/Mumme-IT/scion-terraform-provider/internal/provider/health"
	"github.com/Mumme-IT/scion-terraform-provider/internal/provider/lookups"
	"github.com/Mumme-IT/scion-terraform-provider/internal/provider/preset"
	"github.com/Mumme-IT/scion-terraform-provider/internal/provider/scim"
	"github.com/Mumme-IT/scion-terraform-provider/internal/provider/serviceaccount"
	"github.com/Mumme-IT/scion-terraform-provider/internal/provider/trigger"
	"github.com/Mumme-IT/scion-terraform-provider/internal/provider/triggeraction"
	"github.com/hashicorp/terraform-plugin-framework/action"
	"github.com/hashicorp/terraform-plugin-framework/datasource"
	"github.com/hashicorp/terraform-plugin-framework/resource"
)

// Register feature constructors here. Configure passes a *hub.Client as
// ProviderData to data sources, resources, and actions.

func (*scionProvider) DataSources(context.Context) []func() datasource.DataSource {
	return []func() datasource.DataSource{
		experiments.NewAdminDataSource,
		experiments.NewDataSource,
		githubapp.NewAppDataSource,
		githubapp.NewInstallationDataSource,
		githubapp.NewInstallationReportDataSource,
		githubapp.NewInstallationsDataSource,
		health.NewAdminHealthDataSource,
		health.NewHubReadinessDataSource,
		health.NewOIDCDiscoveryDataSource,
		health.NewPublicSettingsDataSource,
		lookups.NewProject,
		lookups.NewProjectGitHub,
		lookups.NewProjectGitHubTriggerSettings,
		lookups.NewTemplate,
		preset.NewDataSource,
		scim.NewConfigDataSource,
		scim.NewSCMProvidersDataSource,
		scim.NewTokensDataSource,
		serviceaccount.NewDataSource,
	}
}

func (*scionProvider) Resources(context.Context) []func() resource.Resource {
	return []func() resource.Resource{
		experiments.NewOverrideResource,
		serviceaccount.NewResource,
		trigger.NewResource,
	}
}

func (*scionProvider) Actions(context.Context) []func() action.Action {
	return []func() action.Action{
		githubapp.NewDiscoverInstallationsAction,
		githubapp.NewSyncPermissionsAction,
		scim.NewConfigSetAction,
		scim.NewTokenRevokeAction,
		serviceaccount.NewVerifyAction,
		triggeraction.NewPause,
		triggeraction.NewResume,
	}
}
