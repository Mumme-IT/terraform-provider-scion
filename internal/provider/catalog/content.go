package catalog

import (
	"bytes"
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"unicode"

	"github.com/hashicorp/terraform-plugin-framework/diag"
	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema"
	"github.com/hashicorp/terraform-plugin-framework/types"
)

const (
	maxContentFiles = 20_000
	maxContentSize  = 50 << 20
	unpublished     = "unpublished"
)

var sha256Pattern = regexp.MustCompile(`^sha256:[0-9a-f]{64}$`)

type contentFields struct {
	ContentFiles  types.Map    `tfsdk:"content_files"`
	TakeoverHash  types.String `tfsdk:"content_takeover_hash"`
	ManagedFiles  types.List   `tfsdk:"managed_manifest"`
	NeedsRecovery types.Bool   `tfsdk:"content_recovery_required"`
}

func contentAttributes(managed schema.ListNestedAttribute) map[string]schema.Attribute {
	managed.Description = "Complete manifest computed from local files during planning. In state, null until managed content is verified as published."
	return map[string]schema.Attribute{
		"content_files": schema.MapAttribute{
			Optional: true, ElementType: types.StringType,
			Description: "Complete desired content: map each remote relative path to a local regular file. " +
				"Remove a key to delete that file from the published manifest. Omit the map to relinquish content management without changing published files. " +
				"An empty manifest cannot be published.",
		},
		"content_takeover_hash": schema.StringAttribute{
			Optional: true, Description: "Explicitly assume content ownership of an existing metadata-only entry. " +
				"Set this to the observed content_hash, or to \"unpublished\" if the entry has no hash and no files. " +
				"Required only when starting to manage an existing entry; may be removed once ownership is established.",
		},
		"managed_manifest": managed,
		"content_recovery_required": schema.BoolAttribute{
			Computed: true, Description: "True if creation retained the catalog entry after content publication failed.",
		},
	}
}

func (fields contentFields) validate(diags *diag.Diagnostics) {
	if !fields.TakeoverHash.IsNull() && !fields.TakeoverHash.IsUnknown() {
		value := fields.TakeoverHash.ValueString()
		if fields.ContentFiles.IsNull() || (value != unpublished && !sha256Pattern.MatchString(value)) {
			diags.AddAttributeError(path.Root("content_takeover_hash"), "Invalid Content Ownership Signal",
				"Set content_files and supply a SHA-256 content hash or \"unpublished\".")
		}
	}
	if fields.ContentFiles.IsNull() || fields.ContentFiles.IsUnknown() {
		return
	}
	entries := fields.ContentFiles.Elements()
	if len(entries) == 0 || len(entries) > maxContentFiles {
		diags.AddAttributeError(path.Root("content_files"), "Invalid Catalog Content",
			"Supply between 1 and 20000 files.")
		return
	}
	for name, element := range entries {
		local := element.(types.String)
		if !fs.ValidPath(name) || name == "." || strings.ContainsRune(name, '\\') ||
			strings.ContainsFunc(name, unicode.IsControl) || !filepath.IsLocal(filepath.FromSlash(name)) ||
			(!local.IsUnknown() && local.ValueString() == "") {
			diags.AddAttributeError(path.Root("content_files"), "Invalid Catalog Content Path",
				"Use canonical relative remote paths and nonempty local file paths.")
			return
		}
		for i := strings.LastIndexByte(name, '/'); i >= 0; i = strings.LastIndexByte(name[:i], '/') {
			if _, exists := entries[name[:i]]; exists {
				diags.AddAttributeError(path.Root("content_files"), "Conflicting Catalog Content Paths",
					"A file path cannot also be a directory prefix.")
				return
			}
		}
	}
}

func (fields contentFields) sources() map[string]string {
	if fields.ContentFiles.IsUnknown() {
		return nil
	}
	sources := make(map[string]string, len(fields.ContentFiles.Elements()))
	for name, value := range fields.ContentFiles.Elements() {
		localPath := value.(types.String)
		if localPath.IsUnknown() {
			return nil
		}
		sources[name] = localPath.ValueString()
	}
	return sources
}

func localManifest(sources map[string]string) ([]manifestFile, error) {
	names := make([]string, 0, len(sources))
	for name := range sources {
		names = append(names, name)
	}
	slices.Sort(names)
	files := make([]manifestFile, 0, len(names))
	for _, name := range names {
		file, err := inspectFile(name, sources[name], nil)
		if err != nil {
			return nil, err
		}
		files = append(files, file)
	}
	return files, nil
}

func inspectFile(name, localPath string, copyTo io.Writer) (manifestFile, error) {
	// Check before opening so that ordinary pipes and devices are not opened.
	info, err := os.Stat(localPath)
	if err != nil || !info.Mode().IsRegular() || info.Size() > maxContentSize {
		return manifestFile{}, fmt.Errorf("content file %q must be a readable regular file no larger than 50 MiB", name)
	}
	file, err := os.Open(localPath)
	if err != nil {
		return manifestFile{}, fmt.Errorf("cannot open content file %q", name)
	}
	defer file.Close()
	info, err = file.Stat()
	if err != nil || !info.Mode().IsRegular() || info.Size() > maxContentSize {
		return manifestFile{}, fmt.Errorf("content file %q is no longer a regular file of supported size", name)
	}
	hasher := sha256.New()
	var dest io.Writer = hasher
	if copyTo != nil {
		dest = io.MultiWriter(hasher, copyTo)
	}
	size, err := io.Copy(dest, io.LimitReader(file, maxContentSize+1))
	if err != nil || size != info.Size() {
		return manifestFile{}, fmt.Errorf("cannot read the full content file %q", name)
	}
	mode := "0644"
	if info.Mode().Perm()&0111 != 0 {
		mode = "0755"
	}
	return manifestFile{Path: name, Size: size, Hash: fmt.Sprintf("sha256:%x", hasher.Sum(nil)), Mode: mode}, nil
}

func stagedBytes(expected manifestFile, localPath string) ([]byte, error) {
	var body bytes.Buffer
	current, err := inspectFile(expected.Path, localPath, &body)
	if err == nil && current != expected {
		err = fmt.Errorf("content file %q changed since planning; plan again", expected.Path)
	}
	return body.Bytes(), err
}

func (fields contentFields) applyManifest(ctx context.Context, diags *diag.Diagnostics) []manifestFile {
	if fields.ContentFiles.IsNull() {
		return nil
	}
	sources := fields.sources()
	if sources == nil || fields.ManagedFiles.IsUnknown() || fields.ManagedFiles.IsNull() {
		diags.AddError("Unresolved Catalog Content", "The local file paths and their manifest must be known before applying.")
		return nil
	}
	files, err := localManifest(sources)
	if err != nil {
		diags.AddAttributeError(path.Root("content_files"), "Cannot Read Catalog Content", err.Error()+".")
		return nil
	}
	expected := manifestList(ctx, files, diags)
	if !fields.ManagedFiles.Equal(expected) {
		diags.AddAttributeError(path.Root("content_files"), "Catalog Content Changed Since Planning",
			"The local files no longer match the planned manifest. Plan again.")
	}
	return files
}

func manifestList(ctx context.Context, files []manifestFile, diags *diag.Diagnostics) types.List {
	if files == nil {
		files = []manifestFile{}
	}
	list, listDiags := types.ListValueFrom(ctx, manifestElementType, files)
	diags.Append(listDiags...)
	return list
}

var _ resource.ResourceWithModifyPlan = (*metadataResource)(nil)

func (r *metadataResource) ModifyPlan(ctx context.Context, req resource.ModifyPlanRequest, resp *resource.ModifyPlanResponse) {
	var recovery types.Bool
	if !req.State.Raw.IsNull() {
		resp.Diagnostics.Append(req.State.GetAttribute(ctx, path.Root("content_recovery_required"), &recovery)...)
	}
	if req.Plan.Raw.IsNull() {
		checkContentRecovery(recovery, &resp.Diagnostics)
		return
	}
	if recovery.ValueBool() {
		resp.Diagnostics.Append(resp.Plan.SetAttribute(ctx, path.Root("content_recovery_required"), types.BoolValue(false))...)
	}
	var fields contentFields
	for name, target := range map[string]any{
		"content_files": &fields.ContentFiles, "content_takeover_hash": &fields.TakeoverHash,
	} {
		resp.Diagnostics.Append(req.Config.GetAttribute(ctx, path.Root(name), target)...)
	}
	if resp.Diagnostics.HasError() {
		return
	}
	fields.validate(&resp.Diagnostics)
	if resp.Diagnostics.HasError() {
		return
	}
	if fields.ContentFiles.IsNull() {
		resp.Diagnostics.Append(resp.Plan.SetAttribute(ctx, path.Root("managed_manifest"), types.ListNull(manifestElementType))...)
		return
	}
	list := types.ListUnknown(manifestElementType)
	if sources := fields.sources(); sources != nil {
		files, err := localManifest(sources)
		if err != nil {
			resp.Diagnostics.AddAttributeError(path.Root("content_files"), "Cannot Read Catalog Content", err.Error()+".")
			return
		}
		list = manifestList(ctx, files, &resp.Diagnostics)
	}
	resp.Diagnostics.Append(resp.Plan.SetAttribute(ctx, path.Root("managed_manifest"), list)...)
	if !req.State.Raw.IsNull() && !list.IsUnknown() {
		prior, _ := r.load(ctx, req.State.Get, &resp.Diagnostics)
		if resp.Diagnostics.HasError() || list.Equal(prior.ManagedFiles) {
			return
		}
	}
	for _, name := range []string{"status", "harness", "content_hash"} {
		resp.Diagnostics.Append(resp.Plan.SetAttribute(ctx, path.Root(name), types.StringUnknown())...)
	}
	if r.kind == templateKind {
		for _, name := range []string{"default_harness_config", "base_template"} {
			resp.Diagnostics.Append(resp.Plan.SetAttribute(ctx, path.Root(name), types.StringUnknown())...)
		}
	}
	resp.Diagnostics.Append(resp.Plan.SetAttribute(ctx, path.Root("content_published"), types.BoolUnknown())...)
	resp.Diagnostics.Append(resp.Plan.SetAttribute(ctx, path.Root("manifest"), types.ListUnknown(manifestElementType))...)
}

func checkContentRecovery(recovery types.Bool, diags *diag.Diagnostics) {
	if recovery.ValueBool() {
		diags.AddError("Incomplete Catalog Content Creation",
			"Terraform retained the existing catalog entry. Untaint the resource, then plan and apply to complete publication before replacing or deleting it.")
	}
}

func (fields contentFields) checkTakeover(prior resourceFields, item catalogItem) error {
	if fields.ContentFiles.IsNull() || !prior.ContentFiles.IsNull() {
		return nil
	}
	hash := fields.TakeoverHash.ValueString()
	if (hash == unpublished && item.ContentHash == "" && len(item.Files) == 0) ||
		(sha256Pattern.MatchString(hash) && hash == item.ContentHash) {
		return nil
	}
	return errors.New("content ownership requires content_takeover_hash matching the current content_hash, or \"unpublished\" for an entry with no hash and no files")
}

func (item catalogItem) contentMatchesState(ctx context.Context, prior itemFields, diags *diag.Diagnostics) bool {
	return item.ContentHash == prior.ContentHash.ValueString() &&
		item.Status == prior.Status.ValueString() &&
		prior.Manifest.Equal(manifestList(ctx, item.Files, diags))
}

func (item catalogItem) publishedManifest(files []manifestFile) bool {
	if item.Status != "active" || len(files) == 0 || !slices.Equal(item.Files, files) {
		return false
	}
	// The pinned Hub supports both aggregate hash versions.
	v1, v2 := sha256.New(), sha256.New()
	for _, file := range files {
		_, _ = io.WriteString(v1, file.Hash)
		_, _ = fmt.Fprintf(v2, "%s\x00%s\x00%s\n", file.Path, file.Mode, file.Hash)
	}
	return item.ContentHash == fmt.Sprintf("sha256:%x", v1.Sum(nil)) ||
		item.ContentHash == fmt.Sprintf("sha256:%x", v2.Sum(nil))
}
