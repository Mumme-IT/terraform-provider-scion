#!/usr/bin/env bash
set -euo pipefail

case "${1:-}" in
    1.11.4|1.14.9) version=$1 ;;
    *) printf 'Usage: bash scripts/check-local.sh <1.11.4|1.14.9>\n' >&2; exit 2 ;;
esac

SCION_CHECK_GO_PROCS=${SCION_CHECK_GO_PROCS:-2}
SCION_CHECK_GO_PACKAGES=${SCION_CHECK_GO_PACKAGES:-1}
SCION_CHECK_GO_TIMEOUT_MINUTES=${SCION_CHECK_GO_TIMEOUT_MINUTES:-15}
for setting in SCION_CHECK_GO_PROCS SCION_CHECK_GO_PACKAGES SCION_CHECK_GO_TIMEOUT_MINUTES; do
    if [[ ! "${!setting}" =~ ^[1-9][0-9]*$ ]]; then
        printf '%s must be a positive integer\n' "$setting" >&2
        exit 2
    fi
done

cd "$(dirname "$0")/.."
work=$(mktemp -d)
trap 'rm -rf -- "$work"' EXIT
mkdir "$work/home"

# Keep tool and cache paths. Do not pass operator settings or credentials to fixtures.
module_cache=$(GOENV=off GOTOOLCHAIN=local go env GOMODCACHE)
build_cache=$(GOENV=off GOTOOLCHAIN=local go env GOCACHE)
offline() {
    env -i PATH="$PATH" HOME="$work/home" TMPDIR="$work" \
        GOTOOLCHAIN=local GOENV=off GOWORK=off GOPROXY=off GOSUMDB=off GOVCS='*:off' \
        GOMODCACHE="$module_cache" GOCACHE="$build_cache" GOMAXPROCS="$SCION_CHECK_GO_PROCS" \
        GOFLAGS="-buildvcs=false -mod=readonly -p=$SCION_CHECK_GO_PACKAGES" \
        TF_CLI_CONFIG_FILE="$work/terraform.rc" TF_IN_AUTOMATION=1 CHECKPOINT_DISABLE=1 "$@"
}

jq -nr --arg path "$work" '"provider_installation {\n  dev_overrides { \"mumme-it/scion\" = \($path | @json) }\n}"' \
    > "$work/terraform.rc"

installed=$(offline terraform version -json | jq -er '.terraform_version')
if [[ "$installed" != "$version" ]]; then
    printf 'Expected Terraform %s on PATH, found %s\n' "$version" "$installed" >&2
    exit 1
fi

printf 'Terraform %s\n' "$installed"
offline go version
offline go list -m github.com/hashicorp/terraform-plugin-framework
offline go build -o "$work/terraform-provider-scion" .
offline terraform fmt -check -recursive
example=(env "TF_DATA_DIR=$work/terraform-data" terraform -chdir=examples/github-pr-label)
offline "${example[@]}" validate -no-color
offline "${example[@]}" providers schema -json > "$work/schema.json"

# Check named contracts, allowing new registrations and fields.
jq -er --arg version "$version" '
    def require($condition; $message): if $condition then . else error($message) end;
    .provider_schemas["registry.terraform.io/mumme-it/scion"]
    | require(.provider.block.attributes.endpoint.optional == true
              and .provider.block.attributes.token.sensitive == true
              and .resource_schemas.scion_trigger.block != null
              and .data_source_schemas.scion_trigger_preset.block != null; "Missing core provider schema")
    | require((.resource_schemas.scion_secret.block.attributes
               | .value_wo.write_only == true and .value_wo.sensitive == true
                 and .value_wo.optional == true and .value_wo.type == "string"
                 and .value_wo_version.optional == true and .value_wo_version.type == "number");
               "Missing write-only secret contract")
    | if $version == "1.11.4" then
        require((.action_schemas // {}) == {}; "Terraform 1.11 must not expose any Actions")
      else
        require(.action_schemas.scion_trigger_pause != null and .action_schemas.scion_trigger_resume != null;
                "Terraform 1.14 must expose trigger pause and resume Actions")
      end
    | "Schema contracts passed"
' "$work/schema.json"

printf 'Go tests: %s package(s) at once, 1 parallel test per package, GOMAXPROCS=%s, timeout=%sm per package\n' \
    "$SCION_CHECK_GO_PACKAGES" "$SCION_CHECK_GO_PROCS" "$SCION_CHECK_GO_TIMEOUT_MINUTES"
if ! offline go test -parallel=1 -timeout="${SCION_CHECK_GO_TIMEOUT_MINUTES}m" -count=1 -json ./... \
    > "$work/test.jsonl"; then
    jq -rjs '
        map(select(.Action == "fail" and .Test == null) | .Package) as $failed
        | .[]
        | select(.Action == "build-output"
                 or (.Action == "output" and (.Package as $package | $failed | index($package) != null)))
        | .Output
    ' "$work/test.jsonl" >&2
    exit 1
fi

jq -ner --arg version "$version" '
    def test_id:
        "\(.Package)/\(.Test)" | ltrimstr("github.com/Mumme-IT/scion-terraform-provider/");
    def passed: {result: "pass"};
    {
      "internal/provider/triggeraction/TestTerraformInvokesActionsOnlyOnExplicitApply": "Terraform \($version) does not support actions",
      "internal/provider/serviceaccount/TestTerraformVerifyIsExplicit": "Terraform Actions require 1.14 or later",
      "internal/provider/schedule/TestTerraformScheduleContract/invoke": "Terraform Actions require 1.14 or later",
      "internal/provider/agent/TestTerraformAgentActionsAreExplicit": "Terraform Actions require 1.14 or later",
      "internal/provider/scheduledevent/TestTerraformScheduledEventContract": "Terraform \($version) does not support actions",
      "internal/provider/gitssh/TestTerraformKnownHostsTrustIsExplicit": "Terraform CLI does not support this contract",
      "internal/provider/skills/TestTerraformPublishRequiresExplicitInvocation": "Terraform \($version) does not support actions"
    }
    | map_values(if $version == "1.11.4" then {result: "skip", reason: .} else passed end) as $actions
    | "internal/compatibility/TestCELGoldensAgainstPinnedScion" as $cel_goldens
    # The default offline environment excludes both optional U01 source paths.
    | ($actions + {
        "internal/provider/credentials/TestTerraformCredentialsOnTLS": passed,
        "internal/provider/schedule/TestTerraformScheduleContract": passed,
        "internal/compatibility/TestProfileRequiresExactVerifiedCommit": passed,
        "internal/compatibility/TestPinnedProfiles": passed,
        ($cel_goldens): {
          result: "skip",
          reason: "set SCION_U01_BASELINE_SOURCE and SCION_U01_COMPARISON_SOURCE to replay the CEL goldens"
        }
      }) as $expected
    | reduce inputs as $event ({};
        if $event.Test == null then .
        else
          ($event | test_id) as $test
          | $expected[$test] as $case
          | if $event.Action == "skip" and $case.result != "skip" then
              error("Unexpected skip: \($test)")
            elif $event.Action == "output" and $case.reason != null
                 and ($event.Output | endswith(": \($case.reason)\n")) then
              .[$test].reason_seen = true
            elif $event.Action == "pass" or $event.Action == "skip" then
              .[$test].result = $event.Action
            else . end
        end)
    | . as $results
    | ($expected | to_entries[] | .key as $test | .value as $case
        | if $results[$test].result != $case.result then error("Expected \($case.result): \($test)")
          elif $case.result == "pass" then empty
          elif $results[$test].reason_seen != true then error("Unexpected skip reason: \($test)")
          elif $test == $cel_goldens then "Not run (requires both pinned Scion source trees): \($test)"
          else "Skipped on \($version): \($test)" end),
      "Go tests passed"
' "$work/test.jsonl"
