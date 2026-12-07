package triggeraction

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"testing"
)

func TestTerraformInvokesActionsOnlyOnExplicitApply(t *testing.T) {
	terraform, err := exec.LookPath("terraform")
	if err != nil {
		t.Skip("Terraform CLI is not installed")
	}
	dir := t.TempDir()
	mirror := filepath.Join(dir, "mirror")
	binDir := filepath.Join(mirror, "registry.terraform.io", "mumme-it", "scion", "0.0.1", runtime.GOOS+"_"+runtime.GOARCH)
	if err := os.MkdirAll(binDir, 0o700); err != nil {
		t.Fatal(err)
	}
	binary := filepath.Join(binDir, "terraform-provider-scion_v0.0.1")
	if runtime.GOOS == "windows" {
		binary += ".exe"
	}

	write := func(name, contents string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(dir, name), []byte(contents), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	write("terraform.rc", fmt.Sprintf(`provider_installation {
  filesystem_mirror {
    path    = %q
    include = ["registry.terraform.io/mumme-it/scion"]
  }
}
`, filepath.ToSlash(mirror)))
	write("status", "active")
	write("main.tf", fmt.Sprintf(`
terraform {
  required_providers {
    scion = {
      source  = "mumme-it/scion"
      version = "0.0.1"
    }
  }
}

variable "confirm" {
  type    = bool
  default = true
}

action "scion_trigger_pause" "fixture" {
  config {
    project_id = %q
    trigger_id = %q
  }
}

action "scion_trigger_resume" "fixture" {
  config {
    project_id = %q
    trigger_id = %q
    confirm    = var.confirm
  }
}
`, testProjectID, testTriggerID, testProjectID, testTriggerID))

	run := func(dropResponse bool, wantFailure bool, args ...string) string {
		t.Helper()
		cmd := exec.CommandContext(t.Context(), terraform, args...)
		cmd.Dir = dir
		cmd.Env = []string{
			"PATH=" + os.Getenv("PATH"),
			"HOME=" + dir,
			"TF_CLI_CONFIG_FILE=" + filepath.Join(dir, "terraform.rc"),
			"TF_IN_AUTOMATION=1",
			"CHECKPOINT_DISABLE=1",
			"SCION_ACTION_FIXTURE_DIR=" + dir,
		}
		if dropResponse {
			cmd.Env = append(cmd.Env, "SCION_ACTION_FIXTURE_DROP_RESPONSE=1")
		}
		output, err := cmd.CombinedOutput()
		if (err != nil) != wantFailure {
			t.Fatalf("terraform %s: %v\n%s", strings.Join(args, " "), err, output)
		}
		return string(output)
	}

	var version struct {
		TerraformVersion string `json:"terraform_version"`
	}
	if err := json.Unmarshal([]byte(run(false, false, "version", "-json")), &version); err != nil {
		t.Fatal(err)
	}
	majorText, rest, _ := strings.Cut(version.TerraformVersion, ".")
	minorText, _, _ := strings.Cut(rest, ".")
	major, majorErr := strconv.Atoi(majorText)
	minor, minorErr := strconv.Atoi(minorText)
	if majorErr != nil || minorErr != nil {
		t.Fatalf("unrecognized Terraform version %q", version.TerraformVersion)
	}
	if major < 1 || (major == 1 && minor < 14) {
		t.Skipf("Terraform %s does not support actions", version.TerraformVersion)
	}
	t.Logf("Terraform %s", version.TerraformVersion)

	cmd := exec.CommandContext(t.Context(), "go", "build", "-o", binary, "./testdata/provider")
	if output, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("build fixture provider: %v\n%s", err, output)
	}

	checkCalls := func(want string) {
		t.Helper()
		calls, err := os.ReadFile(filepath.Join(dir, "calls"))
		if err != nil && !errors.Is(err, os.ErrNotExist) {
			t.Fatal(err)
		}
		if got := strings.Join(strings.Fields(string(calls)), " "); got != want {
			t.Fatalf("Hub fixture calls %q, want %q", got, want)
		}
	}
	expectOutput := func(text, want string) {
		t.Helper()
		if !strings.Contains(strings.Join(strings.Fields(text), " "), want) {
			t.Fatalf("Terraform output does not contain %q:\n%s", want, text)
		}
	}

	run(false, false, "init", "-input=false", "-no-color")
	run(false, false, "apply", "-input=false", "-no-color", "-auto-approve")
	run(false, false, "plan", "-input=false", "-no-color", "-invoke=action.scion_trigger_pause.fixture", "-out=pause.plan")
	checkCalls("")
	expectOutput(run(false, false, "apply", "-input=false", "-no-color", "pause.plan"), "active to paused")
	checkCalls("read pause read")

	expectOutput(run(false, true, "apply", "-input=false", "-no-color", "-auto-approve", "-invoke=action.scion_trigger_resume.fixture", "-var=confirm=false"), "Trigger resume requires confirmation")
	checkCalls("read pause read")
	expectOutput(run(false, false, "apply", "-input=false", "-no-color", "-auto-approve", "-invoke=action.scion_trigger_resume.fixture"), "paused to active")
	checkCalls("read pause read read resume read")

	write("status", "paused")
	run(false, false, "apply", "-input=false", "-no-color", "-auto-approve")
	checkCalls("read pause read read resume read")
	status, err := os.ReadFile(filepath.Join(dir, "status"))
	if err != nil {
		t.Fatal(err)
	}
	if string(status) != "paused" {
		t.Fatalf("ordinary apply changed the externally paused trigger to %q", status)
	}

	expectOutput(run(true, true, "apply", "-input=false", "-no-color", "-auto-approve", "-invoke=action.scion_trigger_resume.fixture"), "Read-back observed active")
	checkCalls("read pause read read resume read read resume read")
}
