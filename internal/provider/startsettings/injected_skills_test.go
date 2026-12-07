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
				addInjectedSkillRequest: addInjectedSkillRequest{SkillURI: "skill://fixture-build", SkillAs: "build", SortOrder: 1},
				ID:                      "c0000000-0000-4000-8000-000000000001",
				SkillName:               "Fixture build",
				SkillSlug:               "fixture-build",
			},
			{
				addInjectedSkillRequest: addInjectedSkillRequest{SkillURI: "skill://fixture-test", Optional: true, SortOrder: 2},
				ID:                      "c0000000-0000-4000-8000-000000000002",
			},
		}},
		{"user", []injectedSkillEntry{{
			addInjectedSkillRequest: addInjectedSkillRequest{SkillURI: "skill://fixture-review", AllowProgeny: true, SortOrder: 1},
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
	wantSystem := []hubInjectedSkillReference{{URI: "scion-platform://fixture-system", Scope: "platform"}}
	if !reflect.DeepEqual(setting.System, wantSystem) {
		t.Fatalf("system = %+v, want %+v", setting.System, wantSystem)
	}
	wantUserDefined := []hubInjectedSkillReference{{URI: "skill://fixture-shared", As: "shared", Optional: true}}
	if !reflect.DeepEqual(setting.UserDefined, wantUserDefined) {
		t.Fatalf("user-defined = %+v, want %+v", setting.UserDefined, wantUserDefined)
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
