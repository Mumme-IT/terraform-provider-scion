package compatibility_test

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"testing"

	"github.com/Mumme-IT/scion-terraform-provider/internal/compatibility"
)

func TestCELGoldensAgainstPinnedScion(t *testing.T) {
	baseline := os.Getenv("SCION_U01_BASELINE_SOURCE")
	comparison := os.Getenv("SCION_U01_COMPARISON_SOURCE")
	if baseline == "" && comparison == "" {
		t.Skip("set SCION_U01_BASELINE_SOURCE and SCION_U01_COMPARISON_SOURCE to replay the CEL goldens")
	}
	if baseline == "" || comparison == "" {
		t.Fatal("the CEL comparison requires both local source trees")
	}
	oracle, err := filepath.Abs("testdata/cel_oracle_test.go")
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name, commit, source string
	}{
		{"baseline", compatibility.BaselineCommit, baseline},
		{"comparison", compatibility.ComparisonCommit, comparison},
	} {
		t.Run(tc.name, func(t *testing.T) {
			profile, ok := compatibility.ForVerifiedCommit(tc.commit)
			if !ok {
				t.Fatal("no offline profile for the pin")
			}
			// The overlay runs the same test against both original engines,
			// without copying Scion code or modifying either source tree.
			target, err := filepath.Abs(filepath.Join(tc.source, "pkg/triggerrule/u01_compatibility_test.go"))
			if err != nil {
				t.Fatal(err)
			}
			overlay, err := json.Marshal(map[string]any{"Replace": map[string]string{target: oracle}})
			if err != nil {
				t.Fatal(err)
			}
			overlayPath := filepath.Join(t.TempDir(), "overlay.json")
			if err := os.WriteFile(overlayPath, overlay, 0600); err != nil {
				t.Fatal(err)
			}
			cmd := exec.CommandContext(t.Context(), filepath.Join(runtime.GOROOT(), "bin", "go"),
				"test", "-p", "1", "-overlay", overlayPath, "-run", "^TestU01CELGoldens$", "-count=1", "./pkg/triggerrule")
			cmd.Dir = tc.source
			cmd.Env = append(os.Environ(),
				"GOTOOLCHAIN=local", "GOWORK=off", "GOFLAGS=-mod=readonly", "GOPROXY=off", "GOSUMDB=off",
				"SCION_U01_EXPECTED_ENV="+strconv.Itoa(profile.CELVersion),
			)
			if output, err := cmd.CombinedOutput(); err != nil {
				t.Fatalf("run CEL goldens for %s: %v\n%s", tc.commit, err, output)
			}
		})
	}
}
