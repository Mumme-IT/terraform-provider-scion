package skills

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"unicode"

	"github.com/hashicorp/terraform-plugin-framework/datasource"
	"github.com/hashicorp/terraform-plugin-framework/datasource/schema"
	"github.com/hashicorp/terraform-plugin-framework/types"
)

type lookup struct {
	name   string
	desc   string
	attrs  map[string]schema.Attribute
	read   func(context.Context, hubClient, datasource.ReadRequest, *datasource.ReadResponse) error
	client hubClient
}

func (d *lookup) Metadata(_ context.Context, req datasource.MetadataRequest, resp *datasource.MetadataResponse) {
	resp.TypeName = req.ProviderTypeName + "_" + d.name
}

func (d *lookup) Schema(_ context.Context, _ datasource.SchemaRequest, resp *datasource.SchemaResponse) {
	resp.Schema = schema.Schema{Description: d.desc, Attributes: d.attrs}
}

func (d *lookup) Configure(_ context.Context, req datasource.ConfigureRequest, resp *datasource.ConfigureResponse) {
	d.client = configureClient(req.ProviderData, &resp.Diagnostics)
}

func (d *lookup) Read(ctx context.Context, req datasource.ReadRequest, resp *datasource.ReadResponse) {
	if err := d.read(ctx, d.client, req, resp); err != nil {
		report(&resp.Diagnostics, d.name+" lookup", err)
	}
}

func computedStrings(names ...string) map[string]schema.Attribute {
	attrs := make(map[string]schema.Attribute, len(names))
	for _, name := range names {
		attrs[name] = schema.StringAttribute{Computed: true}
	}
	return attrs
}

// NewSkillDataSource looks up a skill by UUID.
func NewSkillDataSource() datasource.DataSource {
	attrs := computedStrings("name", "slug", "description", "scope", "scope_id", "owner_id", "status", "hub_fingerprint")
	attrs["id"] = schema.StringAttribute{Required: true}
	attrs["tags"] = schema.ListAttribute{Computed: true, ElementType: types.StringType}
	return &lookup{name: "skill", desc: "Reads skill metadata by UUID.", attrs: attrs, read: readSkillData}
}

func readSkillData(ctx context.Context, client hubClient, req datasource.ReadRequest, resp *datasource.ReadResponse) error {
	var model skillModel
	resp.Diagnostics.Append(req.Config.Get(ctx, &model)...)
	if resp.Diagnostics.HasError() {
		return nil
	}
	item, err := readSkill(ctx, client, model.ID.ValueString())
	if err != nil {
		return err
	}
	resp.Diagnostics.Append(resp.State.Set(ctx, skillState(ctx, item, client.EndpointFingerprint(), &resp.Diagnostics))...)
	return nil
}

// NewSkillRegistryDataSource looks up a registry by UUID.
func NewSkillRegistryDataSource() datasource.DataSource {
	attrs := computedStrings("name", "endpoint", "description", "type", "trust_level", "resolve_path", "status", "created_by", "hub_fingerprint")
	attrs["id"] = schema.StringAttribute{Required: true}
	return &lookup{name: "skill_registry", desc: "Reads registry metadata by UUID without credentials or pins.", attrs: attrs, read: readRegistryData}
}

func readRegistryData(ctx context.Context, client hubClient, req datasource.ReadRequest, resp *datasource.ReadResponse) error {
	var model registryModel
	resp.Diagnostics.Append(req.Config.Get(ctx, &model)...)
	if resp.Diagnostics.HasError() {
		return nil
	}
	item, err := readRegistry(ctx, client, model.ID.ValueString())
	if err != nil {
		return err
	}
	resp.Diagnostics.Append(resp.State.Set(ctx, registryState(item, client.EndpointFingerprint()))...)
	return nil
}

func fileSchema() schema.ListNestedAttribute {
	return schema.ListNestedAttribute{Computed: true, NestedObject: schema.NestedAttributeObject{
		Attributes: map[string]schema.Attribute{
			"path": schema.StringAttribute{Computed: true},
			"size": schema.Int64Attribute{Computed: true},
			"hash": schema.StringAttribute{Computed: true},
			"mode": schema.StringAttribute{Computed: true},
		},
	}}
}

type versionFields struct {
	VersionID   types.String `tfsdk:"version_id"`
	Number      types.String `tfsdk:"version"`
	Status      types.String `tfsdk:"status"`
	PublisherID types.String `tfsdk:"publisher_id"`
	Hash        types.String `tfsdk:"content_hash"`
	HashV2      types.String `tfsdk:"content_hash_v2"`
	Files       types.List   `tfsdk:"files"`
}

type versionModel struct {
	SkillID types.String `tfsdk:"skill_id"`
	versionFields
}

func manifestState(ctx context.Context, files []manifestFile, resp *datasource.ReadResponse) types.List {
	if files == nil {
		files = []manifestFile{}
	}
	result, conversion := types.ListValueFrom(ctx, fileSchema().NestedObject.Type(), files)
	resp.Diagnostics.Append(conversion...)
	return result
}

func versionState(ctx context.Context, item version, resp *datasource.ReadResponse) versionFields {
	return versionFields{
		VersionID: types.StringValue(item.ID), Number: types.StringValue(item.Number), Status: types.StringValue(item.Status),
		PublisherID: types.StringValue(item.PublisherID), Hash: types.StringValue(item.Hash), HashV2: types.StringValue(item.HashV2),
		Files: manifestState(ctx, item.Files, resp),
	}
}

func versionSchema() map[string]schema.Attribute {
	attrs := computedStrings("version_id", "version", "status", "publisher_id", "content_hash", "content_hash_v2")
	attrs["files"] = fileSchema()
	return attrs
}

// NewSkillVersion reads version metadata and its manifest.
func NewSkillVersion() datasource.DataSource {
	return versionLookup("skill_version", "Reads one skill version by UUID, including its manifest.", false)
}

// NewSkillManifest reads the manifest of a published or deprecated skill version.
func NewSkillManifest() datasource.DataSource {
	return versionLookup("skill_manifest", "Reads the manifest of a published or deprecated skill version by UUID.", true)
}

func versionLookup(name, desc string, onlyPublished bool) datasource.DataSource {
	attrs := versionSchema()
	attrs["skill_id"] = schema.StringAttribute{Required: true}
	attrs["version_id"] = schema.StringAttribute{Required: true}
	return &lookup{name: name, desc: desc, attrs: attrs, read: func(ctx context.Context, client hubClient, req datasource.ReadRequest, resp *datasource.ReadResponse) error {
		var model versionModel
		resp.Diagnostics.Append(req.Config.Get(ctx, &model)...)
		if resp.Diagnostics.HasError() {
			return nil
		}
		item, err := readVersion(ctx, client, model.SkillID.ValueString(), model.VersionID.ValueString())
		if err != nil {
			return err
		}
		if onlyPublished && (item.Status != "published" && item.Status != "deprecated" || len(item.Files) == 0) {
			return errors.New("the version does not have a published manifest")
		}
		model.versionFields = versionState(ctx, item, resp)
		resp.Diagnostics.Append(resp.State.Set(ctx, model)...)
		return nil
	}}
}

type versionsModel struct {
	SkillID types.String    `tfsdk:"skill_id"`
	Items   []versionFields `tfsdk:"versions"`
}

// NewSkillVersions lists the versions visible to the caller.
func NewSkillVersions() datasource.DataSource {
	return &lookup{
		name: "skill_versions", desc: "Lists all visible skill versions and their manifests. An incomplete Hub list is an error.",
		attrs: map[string]schema.Attribute{
			"skill_id": schema.StringAttribute{Required: true},
			"versions": schema.ListNestedAttribute{Computed: true, NestedObject: schema.NestedAttributeObject{Attributes: versionSchema()}},
		},
		read: readVersionsData,
	}
}

func readVersionsData(ctx context.Context, client hubClient, req datasource.ReadRequest, resp *datasource.ReadResponse) error {
	var model versionsModel
	resp.Diagnostics.Append(req.Config.Get(ctx, &model)...)
	if resp.Diagnostics.HasError() {
		return nil
	}
	items, err := listVersions(ctx, client, model.SkillID.ValueString())
	if err != nil {
		return err
	}
	model.Items = make([]versionFields, 0, len(items))
	for _, item := range items {
		model.Items = append(model.Items, versionState(ctx, item, resp))
	}
	resp.Diagnostics.Append(resp.State.Set(ctx, model)...)
	return nil
}

type resolutionModel struct {
	SkillID    types.String `tfsdk:"skill_id"`
	Constraint types.String `tfsdk:"version_constraint"`
	URI        types.String `tfsdk:"uri"`
	Project    types.String `tfsdk:"project_id"`
	User       types.String `tfsdk:"user_id"`
	Name       types.String `tfsdk:"name"`
	Deprecated types.Bool   `tfsdk:"deprecated"`
	versionFields
}

type skillRef struct {
	URI string `json:"uri"`
}

// NewSkillResolution resolves a version constraint or one skill URI.
func NewSkillResolution() datasource.DataSource {
	attrs := versionSchema()
	for _, name := range []string{"skill_id", "version_constraint", "uri", "project_id", "user_id"} {
		attrs[name] = schema.StringAttribute{Optional: true}
	}
	attrs["name"] = schema.StringAttribute{Computed: true}
	attrs["deprecated"] = schema.BoolAttribute{Computed: true}
	return &lookup{name: "skill_resolution", desc: "Resolves a skill URI or a UUID with an optional version constraint. No URLs or download tokens are returned.", attrs: attrs, read: readResolution}
}

func safeSkillReference(raw string) bool {
	if raw == "" || strings.ContainsAny(raw, "?#\\") || strings.ContainsFunc(raw, unicode.IsControl) {
		return false
	}
	if !strings.Contains(raw, "://") {
		return true // Scion also accepts bare names with an optional version.
	}
	if strings.HasPrefix(raw, "skill://") {
		base, version, hasVersion := strings.Cut(raw, "@")
		u, err := url.Parse(base)
		return err == nil && (u.Hostname() != "" || strings.HasPrefix(u.Path, "/")) && u.Port() == "" &&
			(!hasVersion || version != "" && !strings.ContainsAny(version, "@/"))
	}
	u, err := url.Parse(raw)
	return err == nil && u.Scheme == "gh" && u.Hostname() != "" && u.User == nil && u.Port() == ""
}

func safeDiscoveredReference(raw string) bool {
	if safeSkillReference(raw) || publicHTTPSURL(raw) {
		return true
	}
	u, err := url.Parse(raw)
	return err == nil && (u.Scheme == "gl" || u.Scheme == "ado" || u.Scheme == "bb") &&
		u.Hostname() != "" && u.User == nil && u.Port() == "" && !strings.ContainsAny(raw, "?#\\")
}

func optionalUUID(v string) bool {
	return v == "" || uuid.MatchString(v)
}

func readResolution(ctx context.Context, client hubClient, req datasource.ReadRequest, resp *datasource.ReadResponse) error {
	var model resolutionModel
	resp.Diagnostics.Append(req.Config.Get(ctx, &model)...)
	if resp.Diagnostics.HasError() {
		return nil
	}
	id, ref := model.SkillID.ValueString(), model.URI.ValueString()
	project, user := model.Project.ValueString(), model.User.ValueString()
	if (id == "") == (ref == "") {
		return errors.New("set exactly one of skill_id or uri")
	}
	if id != "" {
		if project != "" || user != "" {
			return errors.New("project_id and user_id apply only to URI resolution")
		}
		item, err := resolveVersion(ctx, client, id, model.Constraint.ValueString())
		if err != nil {
			return err
		}
		model.versionFields = versionState(ctx, item, resp)
		model.Deprecated = types.BoolValue(item.Status == "deprecated")
	} else {
		if !model.Constraint.IsNull() || !safeSkillReference(ref) || !optionalUUID(project) || !optionalUUID(user) {
			return errors.New("URI resolution requires a credential-free skill URI and valid optional scope IDs; put the version in the URI")
		}
		body := struct {
			Skills  []skillRef `json:"skills"`
			Project string     `json:"projectId,omitempty"`
			User    string     `json:"userId,omitempty"`
		}{[]skillRef{{ref}}, project, user}
		var reply struct {
			Resolved []struct {
				URI        string         `json:"uri"`
				Name       string         `json:"name"`
				Number     string         `json:"resolvedVersion"`
				Hash       string         `json:"contentHash"`
				HashV2     string         `json:"contentHashV2"`
				Deprecated bool           `json:"deprecated"`
				Files      []manifestFile `json:"files"`
			} `json:"resolved"`
			Errors []struct{} `json:"errors"`
		}
		err := exchange(ctx, client, http.MethodPost, []string{"skills", "resolve"}, nil, body, &reply, http.StatusOK)
		if err != nil {
			return err
		}
		if len(reply.Errors) != 0 || len(reply.Resolved) != 1 {
			return errors.New("the Hub did not resolve exactly one requested skill")
		}
		item := reply.Resolved[0]
		if item.URI != ref || item.Name == "" || item.Number == "" || len(item.Files) == 0 {
			return errors.New("the Hub returned a different or incomplete skill resolution")
		}
		if err := validateManifest(item.Files); err != nil {
			return err
		}
		model.Name = types.StringValue(item.Name)
		model.Deprecated = types.BoolValue(item.Deprecated)
		model.Number = types.StringValue(item.Number)
		model.Hash, model.HashV2 = types.StringValue(item.Hash), types.StringValue(item.HashV2)
		model.Files = manifestState(ctx, item.Files, resp)
	}
	resp.Diagnostics.Append(resp.State.Set(ctx, model)...)
	return nil
}

type directoryEntry struct {
	URI  string `json:"uri" tfsdk:"uri"`
	Name string `json:"name" tfsdk:"name"`
}

type directoryModel struct {
	Source  types.String     `tfsdk:"source_url"`
	Project types.String     `tfsdk:"project_id"`
	Skills  []directoryEntry `tfsdk:"skills"`
	Count   types.Int64      `tfsdk:"skill_count"`
}

// NewSkillDirectory discovers skill references under a remote directory.
func NewSkillDirectory() datasource.DataSource {
	return &lookup{
		name: "skill_directory", desc: "Asks Scion to discover skills under an HTTPS repository directory without importing them.",
		attrs: map[string]schema.Attribute{
			"source_url":  schema.StringAttribute{Required: true, Description: "HTTPS directory URL without credentials, query, or fragment."},
			"project_id":  schema.StringAttribute{Optional: true},
			"skills":      schema.ListNestedAttribute{Computed: true, NestedObject: schema.NestedAttributeObject{Attributes: computedStrings("uri", "name")}},
			"skill_count": schema.Int64Attribute{Computed: true},
		},
		read: readDirectory,
	}
}

func readDirectory(ctx context.Context, client hubClient, req datasource.ReadRequest, resp *datasource.ReadResponse) error {
	var model directoryModel
	resp.Diagnostics.Append(req.Config.Get(ctx, &model)...)
	if resp.Diagnostics.HasError() {
		return nil
	}
	if !publicHTTPSURL(model.Source.ValueString()) || !optionalUUID(model.Project.ValueString()) {
		return errors.New("supply a credential-free HTTPS directory URL and a canonical project UUID if needed")
	}
	body := struct {
		Source  string `json:"sourceUrl"`
		Project string `json:"projectId,omitempty"`
	}{model.Source.ValueString(), model.Project.ValueString()}
	reply := struct {
		Skills []directoryEntry `json:"skills"`
		Count  *int64           `json:"count"`
	}{Skills: []directoryEntry{}}
	if err := exchange(ctx, client, http.MethodPost, []string{"skills", "discover-directory"}, nil, body, &reply, http.StatusOK); err != nil {
		return err
	}
	if reply.Count == nil || *reply.Count != int64(len(reply.Skills)) {
		return errors.New("the Hub returned an incomplete skill directory")
	}
	seen := map[string]bool{}
	for _, entry := range reply.Skills {
		if !safeDiscoveredReference(entry.URI) || entry.Name == "" || seen[entry.URI] {
			return errors.New("the Hub returned an invalid or duplicate directory entry")
		}
		seen[entry.URI] = true
	}
	slices.SortFunc(reply.Skills, func(a, b directoryEntry) int { return strings.Compare(a.URI, b.URI) })
	model.Skills, model.Count = reply.Skills, types.Int64Value(*reply.Count)
	resp.Diagnostics.Append(resp.State.Set(ctx, model)...)
	return nil
}
