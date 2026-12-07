package preset

import (
	"testing"

	"cel.dev/cel-go/cel"
	celtypes "cel.dev/cel-go/common/types"
)

// Check the planned expressions with the baseline CEL library. Scion declares
// a typed Event in production; these rules only use its string attributes.
func assertCELMatches(t *testing.T, labelRule, senderRule string) {
	t.Helper()
	env, err := cel.NewEnv(cel.Variable("event", cel.MapType(cel.StringType, cel.MapType(cel.StringType, cel.StringType))))
	if err != nil {
		t.Fatal(err)
	}
	programs := make([]cel.Program, 0, 2)
	for _, expression := range []string{labelRule, senderRule} {
		ast, issues := env.Compile(expression)
		if issues.Err() != nil {
			t.Fatal(issues.Err())
		}
		program, err := env.Program(ast)
		if err != nil {
			t.Fatal(err)
		}
		programs = append(programs, program)
	}

	for _, tc := range []struct {
		name        string
		label       string
		senderID    string
		wantMatched bool
	}{
		{name: "matching sender", label: "agent:review", senderID: "12345", wantMatched: true},
		{name: "different sender", label: "agent:review", senderID: "12346"},
		{name: "sender login without ID", label: "agent:review"},
		{name: "different new label", label: "agent:build", senderID: "12345"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			attributes := map[string]string{
				"label": tc.label, "is_pull_request": "true", "is_fork": "false",
				"sender_type": "User", "sender_login": "reviewer",
			}
			if tc.senderID != "" {
				attributes["sender_id"] = tc.senderID
			}
			activation := map[string]any{"event": map[string]any{"attributes": attributes}}
			matched := true
			for _, program := range programs {
				result, _, err := program.Eval(activation)
				if err != nil {
					t.Fatal(err)
				}
				matched = matched && result == celtypes.True
			}
			if matched != tc.wantMatched {
				t.Fatalf("rules matched: %t; want %t", matched, tc.wantMatched)
			}
		})
	}
}
