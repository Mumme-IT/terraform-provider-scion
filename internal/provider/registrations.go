package provider

import (
	"context"

	"github.com/Mumme-IT/scion-terraform-provider/internal/provider/adminsettings"
	"github.com/Mumme-IT/scion-terraform-provider/internal/provider/broker"
	"github.com/Mumme-IT/scion-terraform-provider/internal/provider/catalog"
	"github.com/Mumme-IT/scion-terraform-provider/internal/provider/credentials"
	"github.com/Mumme-IT/scion-terraform-provider/internal/provider/experiments"
	"github.com/Mumme-IT/scion-terraform-provider/internal/provider/githubapp"
	"github.com/Mumme-IT/scion-terraform-provider/internal/provider/githubproject"
	"github.com/Mumme-IT/scion-terraform-provider/internal/provider/health"
	"github.com/Mumme-IT/scion-terraform-provider/internal/provider/lookups"
	"github.com/Mumme-IT/scion-terraform-provider/internal/provider/membership"
	"github.com/Mumme-IT/scion-terraform-provider/internal/provider/preset"
	"github.com/Mumme-IT/scion-terraform-provider/internal/provider/project"
	"github.com/Mumme-IT/scion-terraform-provider/internal/provider/projectdirectory"
	"github.com/Mumme-IT/scion-terraform-provider/internal/provider/projectsettings"
	"github.com/Mumme-IT/scion-terraform-provider/internal/provider/quota"
	"github.com/Mumme-IT/scion-terraform-provider/internal/provider/ruleproposal"
	"github.com/Mumme-IT/scion-terraform-provider/internal/provider/schedule"
	"github.com/Mumme-IT/scion-terraform-provider/internal/provider/scim"
	"github.com/Mumme-IT/scion-terraform-provider/internal/provider/serviceaccount"
	"github.com/Mumme-IT/scion-terraform-provider/internal/provider/systemone"
	"github.com/Mumme-IT/scion-terraform-provider/internal/provider/trigger"
	"github.com/Mumme-IT/scion-terraform-provider/internal/provider/triggeraction"
	"github.com/Mumme-IT/scion-terraform-provider/internal/provider/triggerobservations"
	"github.com/Mumme-IT/scion-terraform-provider/internal/provider/webhook"
	"github.com/hashicorp/terraform-plugin-framework/action"
	"github.com/hashicorp/terraform-plugin-framework/datasource"
	"github.com/hashicorp/terraform-plugin-framework/resource"
)

// Register feature constructors here. Configure passes a *hub.Client as
// ProviderData to data sources, resources, and actions.

func (*scionProvider) DataSources(context.Context) []func() datasource.DataSource {
	return []func() datasource.DataSource{
		adminsettings.NewAdminIntegrationsDataSource,
		adminsettings.NewMaintenanceStatusDataSource,
		adminsettings.NewProjectDefaultsDataSource,
		adminsettings.NewServerConfigSchemaDataSource,
		adminsettings.NewServerConfigSectionDataSource,
		broker.NewRuntimeBrokerDataSource,
		broker.NewRuntimeBrokersDataSource,
		catalog.NewCatalogDiscoveryDataSource,
		catalog.NewHarnessConfigDataSource,
		catalog.NewHarnessConfigsDataSource,
		catalog.NewTemplatesDataSource,
		credentials.NewEnvVarsDataSource,
		credentials.NewSecretMetadataDataSource,
		experiments.NewAdminDataSource,
		experiments.NewDataSource,
		githubapp.NewAppDataSource,
		githubapp.NewInstallationDataSource,
		githubapp.NewInstallationReportDataSource,
		githubapp.NewInstallationsDataSource,
		githubproject.NewStatusDataSource,
		health.NewAdminHealthDataSource,
		health.NewHubReadinessDataSource,
		health.NewOIDCDiscoveryDataSource,
		health.NewPublicSettingsDataSource,
		lookups.NewProject,
		lookups.NewProjectGitHub,
		lookups.NewProjectGitHubTriggerSettings,
		lookups.NewTemplate,
		membership.NewProjectMembersDataSource,
		membership.NewProjectVisitorsDataSource,
		membership.NewVisitorGrantsDataSource,
		preset.NewDataSource,
		project.NewExportInventoryDataSource,
		project.NewImportChecklistDataSource,
		project.NewProjectsDataSource,
		projectdirectory.NewProjectSharedDirectoriesDataSource,
		projectsettings.NewMessagePolicyDecisionsDataSource,
		projectsettings.NewProjectMessagingPolicyDataSource,
		projectsettings.NewProjectSettingsDataSource,
		quota.NewEntitlementDataSource,
		quota.NewLimitDataSource,
		quota.NewMetricsSummaryDataSource,
		quota.NewPricingAliasDataSource,
		quota.NewPricingCatalogDataSource,
		quota.NewPricingOverrideDataSource,
		quota.NewQuotaUsageDataSource,
		quota.NewUsageDataSource,
		ruleproposal.NewDetailDataSource,
		ruleproposal.NewListDataSource,
		schedule.NewDataSource,
		schedule.NewHistoryDataSource,
		schedule.NewListDataSource,
		scim.NewConfigDataSource,
		scim.NewSCMProvidersDataSource,
		scim.NewTokensDataSource,
		serviceaccount.NewDataSource,
		systemone.NewAdaptersDataSource,
		systemone.NewInstanceProjectsDataSource,
		triggerobservations.NewTriggerDataSource,
		triggerobservations.NewTriggerDialectsDataSource,
		triggerobservations.NewTriggerEventDataSource,
		triggerobservations.NewTriggerEventsDataSource,
		triggerobservations.NewTriggerFiresDataSource,
		triggerobservations.NewTriggerHistoryDataSource,
		triggerobservations.NewTriggerPresetsDataSource,
		triggerobservations.NewTriggersDataSource,
		webhook.NewDataSource,
		webhook.NewListDataSource,
	}
}

func (*scionProvider) Resources(context.Context) []func() resource.Resource {
	return []func() resource.Resource{
		adminsettings.NewAllowListEntryResource,
		adminsettings.NewLifecycleHookResource,
		adminsettings.NewServerConfigSectionResource,
		broker.NewProjectProviderResource,
		catalog.NewHarnessConfigResource,
		catalog.NewTemplateResource,
		credentials.NewEnvVarResource,
		credentials.NewSecretResource,
		experiments.NewOverrideResource,
		githubproject.NewExtraReposResource,
		githubproject.NewGitIdentityResource,
		githubproject.NewInstallationResource,
		githubproject.NewPermissionsResource,
		membership.NewProjectMemberResource,
		membership.NewProjectVisitorResource,
		project.NewResource,
		projectsettings.NewProjectMessagePolicyResource,
		quota.NewEntitlementResource,
		quota.NewLimitResource,
		quota.NewPricingAliasResource,
		quota.NewPricingOverrideResource,
		schedule.NewResource,
		serviceaccount.NewResource,
		systemone.NewInstanceResource,
		systemone.NewProjectBindingResource,
		trigger.NewResource,
		webhook.NewResource,
	}
}

func (*scionProvider) Actions(context.Context) []func() action.Action {
	return []func() action.Action{
		broker.NewRuntimeBrokerUpdateAction,
		githubapp.NewDiscoverInstallationsAction,
		githubapp.NewSyncPermissionsAction,
		githubproject.NewCheckAction,
		membership.NewProjectTransferOwnershipAction,
		projectsettings.NewProjectMessagePolicyTestAction,
		projectsettings.NewProjectMessagingPolicySetAction,
		projectsettings.NewProjectSettingsSetAction,
		ruleproposal.NewApprove,
		ruleproposal.NewReject,
		ruleproposal.NewWithdraw,
		schedule.NewPauseAction,
		schedule.NewResumeAction,
		schedule.NewRunAction,
		scim.NewConfigSetAction,
		scim.NewTokenRevokeAction,
		serviceaccount.NewVerifyAction,
		systemone.NewProbeAction,
		triggeraction.NewPause,
		triggeraction.NewResume,
		triggerobservations.NewTriggerRenderAction,
		triggerobservations.NewTriggerSimulateAction,
	}
}
