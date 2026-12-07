package startsettings

import (
	"encoding/json"
	"os"
	"reflect"
	"testing"
)

func TestInjectedSkillListFixtures(t *testing.T) {
	for _, tt := range []struct {
		scope string
		want  []injectedSkillEntry
	}{
		{"project", []injectedSkillEntry{
			{
				addInjectedSkillRequest: addInjectedSkillRequest{SkillURI: "scion://fixture-build", SkillAs: "build", SortOrder: 1},
				ID:                      "c0000000-0000-4000-8000-000000000001",
				SkillName:               "Fixture build",
				SkillSlug:               "fixture-build",
			},
			{
				addInjectedSkillRequest: addInjectedSkillRequest{SkillURI: "scion://fixture-test", Optional: true, SortOrder: 2},
				ID:                      "c0000000-0000-4000-8000-000000000002",
			},
		}},
		{"user", []injectedSkillEntry{{
			addInjectedSkillRequest: addInjectedSkillRequest{SkillURI: "scion://fixture-review", AllowProgeny: true, SortOrder: 1},
			ID:                      "c0000000-0000-4000-8000-000000000003",
		}}},
	} {
		t.Run(tt.scope, func(t *testing.T) {
			var list injectedSkillList
			decodeInjectionFixture(t, tt.scope, &list)
			if !reflect.DeepEqual(list.Entries, tt.want) {
				t.Fatalf("entries = %+v, want %+v", list.Entries, tt.want)
			}
		})
	}
}

func TestInjectedSkillRequestShapes(t *testing.T) {
	var setting hubInjectedSkills
	decodeInjectionFixture(t, "hub", &setting)
	wantSystem := []hubInjectedSkillReference{{URI: "scion://fixture-system", Scope: "platform"}}
	if !reflect.DeepEqual(setting.System, wantSystem) {
		t.Fatalf("system = %+v, want %+v", setting.System, wantSystem)
	}
	for _, tt := range []struct {
		name string
		body any
		want string
	}{
		{
			"add user entry",
			addInjectedSkillRequest{SkillURI: "scion://fixture-review", AllowProgeny: true},
			`{"skillUri":"scion://fixture-review","allowProgeny":true}`,
		},
		{
			"set only the hub user-defined list",
			setHubInjectedSkillsRequest{UserDefined: setting.UserDefined},
			`{"user_defined":[{"uri":"scion://fixture-shared","as":"shared","optional":true}]}`,
		},
		{
			"explicitly empty hub user-defined list",
			setHubInjectedSkillsRequest{UserDefined: []hubInjectedSkillReference{}},
			`{"user_defined":[]}`,
		},
	} {
		t.Run(tt.name, func(t *testing.T) {
			got, err := json.Marshal(tt.body)
			if err != nil {
				t.Fatal(err)
			}
			var gotFields, wantFields map[string]any
			if err := json.Unmarshal(got, &gotFields); err != nil {
				t.Fatal(err)
			}
			if err := json.Unmarshal([]byte(tt.want), &wantFields); err != nil {
				t.Fatal(err)
			}
			if !reflect.DeepEqual(gotFields, wantFields) {
				t.Fatalf("request = %s, want %s", got, tt.want)
			}
		})
	}
}

func decodeInjectionFixture(t *testing.T, scope string, target any) {
	t.Helper()
	raw, err := os.ReadFile("testdata/injected_skills_" + scope + ".json")
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(raw, target); err != nil {
		t.Fatal(err)
	}
}
