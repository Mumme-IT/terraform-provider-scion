<a name="t06-isolierte-scion-ingress-baseline"></a>

# T06: Isolated Scion ingress baseline

```sh
mise exec go@1.26.10 -- test/integration/ingress/run.sh /path/to/local/scion-checkout
```

The test requires Linux with unprivileged user and network namespaces, `ip`, Git, Bash, and Python 3. Scion is pinned to `8333e761f381d4baa0ea8019712aa76ec97ea03d` and requires Go 1.26.11. The runner selects that toolchain even if `mise` starts Go 1.26.10. The toolchain and Go modules must already be available locally. The test does not download dependencies.

The runner reads the commit from the local checkout and builds a temporary copy with a Go overlay. It leaves the checkout unchanged. The test starts the real Scion Hub with a temporary SQLite file, its production HTTP router configuration, and real queue workers. It uses preconfigured local installation and binding records, a synthetic App identity, and a separate loopback endpoint in place of GitHub. The namespace has only loopback and cannot reach the host network. The runner stops if it cannot establish isolation.

The Hub compiles the `github.label_added` preset and creates the trigger over HTTP. The fixture adds the sender rule and sets a custom `dispatch_agent` action. Each case uses a new delivery GUID and different signed bytes. Only redelivery reuses both.

The output separates locally signed deliveries, worker results, and simulation. It includes HTTP status codes, IDs, counts, and error classes. It omits signatures, tokens, payloads, and rendered tasks. For each accepted and queued delivery, the test waits for `processed` within a time limit. The complete fire list must be readable without caller-specific filtering. The test checks `simulate` with `includeValues:false`, renders the stored match, and compares the fire list before and after the diagnostics.

On a valid match, the real action attempts a dispatch. The test deliberately runs without a broker. It expects a correlated fire with `status=failed` because the broker is missing. Scion counts only successful fires in `event.fireCount`. Therefore `fireCount` can be `0` even when a failed fire exists. This baseline does not verify a successful agent start.

This baseline creates the trigger without Terraform and does not require T04. A fully successful run has not been recorded. Integrated acceptance with a trigger created through T04 is still pending, as is testing with a real GitHub App and a broker that starts the agent.
