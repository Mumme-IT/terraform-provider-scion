package triggerobservations

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strings"

	"github.com/Mumme-IT/scion-terraform-provider/internal/hub"
	"github.com/hashicorp/terraform-plugin-framework/datasource"
	"github.com/hashicorp/terraform-plugin-framework/datasource/schema"
)

type presetState struct {
	Source  *string         `tfsdk:"source"`
	Presets []presetCatalog `tfsdk:"presets"`
}

type presetCatalog struct {
	ID          string        `json:"id" tfsdk:"id"`
	Source      string        `json:"source" tfsdk:"source"`
	Version     int64         `json:"version" tfsdk:"version"`
	Title       string        `json:"title" tfsdk:"title"`
	Description string        `json:"description" tfsdk:"description"`
	Fields      []presetField `json:"fields" tfsdk:"fields"`
	ActionKinds []string      `json:"action_kinds" tfsdk:"action_kinds"`
}

type presetField struct {
	Name        string          `json:"name" tfsdk:"name"`
	Type        string          `json:"type" tfsdk:"type"`
	Enum        []string        `json:"enum" tfsdk:"enum"`
	Default     json.RawMessage `json:"default" tfsdk:"-"`
	DefaultJSON *string         `json:"-" tfsdk:"default_json"`
	Required    bool            `json:"required" tfsdk:"required"`
	Help        string          `json:"help" tfsdk:"help"`
	Options     *presetOptions  `json:"options" tfsdk:"options"`
}

type presetOptions struct {
	Source string `json:"source" tfsdk:"source"`
}

// NewTriggerPresetsDataSource returns the Hub preset catalog data source.
func NewTriggerPresetsDataSource() datasource.DataSource {
	fields := stringsAttr("name", "type", "help")
	fields["default_json"] = schema.StringAttribute{Computed: true, Description: "Static preset field default as JSON; null when absent."}
	fields["enum"] = listOfStrings()
	fields["required"] = schema.BoolAttribute{Computed: true}
	fields["options"] = schema.SingleNestedAttribute{Computed: true, Attributes: stringsAttr("source")}
	presets := stringsAttr("id", "source", "title", "description")
	addInts(presets, "version")
	presets["fields"] = listOfObjects(fields)
	presets["action_kinds"] = listOfStrings()
	return &dataSource[presetState]{
		name: "_presets", schema: schema.Schema{
			Description: "Lists static trigger preset schemas available on the Hub.",
			Attributes: map[string]schema.Attribute{
				"source":  schema.StringAttribute{Optional: true, Description: "Filter by preset source kind."},
				"presets": listOfObjects(presets),
			},
		},
		read: readPresets,
	}
}

func readPresets(ctx context.Context, client *hub.Client, state *presetState) error {
	query := filterQuery(map[string]*string{"source": state.Source})
	if err := get(ctx, client, []string{"trigger-presets"}, query, &state.Presets); err != nil {
		return err
	}
	if state.Presets == nil {
		return errors.New("The Hub did not return a preset catalog.")
	}
	ids := make(map[string]bool)
	for _, preset := range state.Presets {
		if !slices.Contains(sourceKinds, preset.Source) || !matches(query.Get("source"), preset.Source) ||
			!strings.HasPrefix(preset.ID, preset.Source+".") || preset.Version < 1 || ids[preset.ID] {
			return errors.New("The Hub returned an invalid preset or a preset outside the requested source.")
		}
		ids[preset.ID] = true
		for i := range preset.Fields {
			if err := preset.Fields[i].setDefault(); err != nil {
				return err
			}
		}
	}
	return nil
}

func (field *presetField) setDefault() error {
	var value any
	switch field.Type {
	case "string", "enum", "duration":
		value = new(string)
	case "bool":
		value = new(bool)
	case "list":
		value = new([]string)
	default:
		return errors.New("The Hub returned an unsupported preset field type.")
	}
	if len(field.Default) == 0 || string(field.Default) == "null" {
		return nil
	}
	if err := json.Unmarshal(field.Default, value); err != nil {
		return errors.New("The Hub returned a preset default of the wrong type.")
	}
	encoded, err := json.Marshal(value)
	if err != nil {
		return errors.New("The Hub preset default could not be encoded.")
	}
	text := string(encoded)
	field.DefaultJSON = &text
	return nil
}

type dialectState struct {
	projectInput
	Dialects []dialectCapability `tfsdk:"dialects"`
}

type dialectCapability struct {
	Dialect  string  `json:"dialect" tfsdk:"dialect"`
	Admitted *bool   `json:"admitted" tfsdk:"admitted"`
	Reason   *string `json:"reason" tfsdk:"reason"`
}

// NewTriggerDialectsDataSource returns the project dialect capability data source.
func NewTriggerDialectsDataSource() datasource.DataSource {
	attrs := projectAttributes()
	capability := stringsAttr("dialect", "reason")
	capability["admitted"] = schema.BoolAttribute{Computed: true}
	attrs["dialects"] = listOfObjects(capability)
	return &dataSource[dialectState]{
		name: "_dialects", schema: schema.Schema{Description: "Lists rule dialect capabilities in the specified project.", Attributes: attrs},
		read: readDialects,
	}
}

func readDialects(ctx context.Context, client *hub.Client, state *dialectState) error {
	route, err := state.route("triggers", "dialects")
	if err != nil {
		return err
	}
	if err := get(ctx, client, route, nil, &state.Dialects); err != nil {
		return err
	}
	if state.Dialects == nil {
		return errors.New("The Hub did not return a dialect catalog.")
	}
	seen := make(map[string]bool)
	for i := range state.Dialects {
		row := &state.Dialects[i]
		if !slices.Contains(dialects, row.Dialect) || row.Admitted == nil || seen[row.Dialect] {
			return errors.New("The Hub returned an invalid dialect capability.")
		}
		row.Reason = allowed(row.Reason, []string{"not_granted", "experiment_off", "no_usable_instance"})
		seen[row.Dialect] = true
	}
	return nil
}
