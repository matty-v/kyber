# Release smoke preparation and execution

The [proposed 1.10.0 checklist](../../docs/releases/v1.10.0-checklist.md) covers
**all 106 commits** from v1.8.0 through `3ace6ff`. Its companion JSON contains the
exact full candidate SHA, every change's coverage mapping and 22 approved operator smoke tests, seven CI/artifact/identity prerequisites,
and one separate documentation review. The proposed version is not an approved release. Matt approved the operator
plan and authorized execution in Telegram on 2026-12-03; AWS live testing is
excluded. Approval of test scope is not a successful test result or release approval.

This runner uses Python 3.11+ standard library only. It deploys nothing,
publishes nothing, and never issues a mutating HTTP request. Source cases run
existing local suites; live-build performs only bounded GET requests. Agent
cases provide concrete procedures to execute against disposable test resources.
They require observation files, not an automatic success assertion.

## Prepare and inspect (offline)

```sh
python3 scripts/release/smoke.py validate
python3 scripts/release/smoke.py plan
python3 -m unittest discover -s scripts/release -p 'test_*.py'
```

Read every case's prerequisites, steps, expected results and cleanup before
running. The default local mock has no PostgreSQL and cannot prove durable
security/usage behavior. Do not treat mock screenshot tests as live host tests.
Do not launch the historical weekly e2e workflow as the sole acceptance test:
it documents missing live-Agent fixtures and lifecycle flakiness.

## Create an execution ledger

Supply an **authorized test environment**, never the production URL/context.
The context is recorded for agent-driven commands; the runner itself does not
use kubectl. All mutating commands must independently pin this exact context,
namespace and run-owned resources. Keep the run directory outside the checkout.

```sh
python3 scripts/release/smoke.py init \
  --run-dir /persist/artifacts/kyber-1.10-smoke-RUN \
  --url https://YOUR-TEST-HOST \
  --context YOUR-EXPLICIT-TEST-CONTEXT --namespace kyber-system \
  --test-environment
```

Obtain a **test-only** operator credential from the authorized secret store and
supply `KYBER_SMOKE_API_KEY` in the process environment. Never paste its value
into a command/transcript or save it in the ledger. Auth headers are sent only
to the selected origin's version endpoint; redirects/proxies are disabled and
TLS is verified. HTTP is permitted only on loopback. The full served SHA must
match the manifest, and the API namespace must match the ledger. This probe
does not verify runtime images or the chart; candidate-ci does that separately.

```sh
python3 scripts/release/smoke.py run \
  --run-dir /persist/artifacts/kyber-1.10-smoke-RUN --case live-build
```

Acquire the shared dev lock before deploying through the documented pipeline.
For upgrade/adoption/fault tests provision a separate isolated installation.
Use the CI-published main-channel OCI chart `1.8.0-106-g3ace6ff` for candidate
acceptance. Verify its immutable digest and publisher credential-image assertion
before installation. The raw source-chart GKE dev helper is sufficient for UI
work but lacks this assertion, so it cannot prove managed-key adoption. No
official semver tag is required to consume the existing main-channel artifact.
The same manifest candidate must be used throughout. Run live-build again
before and after each live scenario to catch deployment drift. Record evidence
of those checks, including served build before/after, in that case's evidence.
A changed build, image, config, manifest or target requires reviewing affected
coverage and starting a fresh ledger; do not silently reuse old passes.

## Run automated source suites

Use the exact pinned implementation with committed checklist/runner changes.
Product or test-code drift beyond the candidate is rejected. Checklist-only
additions under docs/ and scripts/release/, plus AGENTS.md and the required-test
workflow (which runs these ledger tests), are allowed; record
the separate source_sha. Do not use a newer implementation merely because it
is on main. New implementation commits require repinning and a new ledger.

Provision tools/services first: Go from go.mod, Helm/envtest, tmux/jq, Node from
.nvmrc, npm ci, and disposable PostgreSQL/Redis for integration. Review the
manifest's `requires_env`; never point test DSNs at a live installation. Tests
remove injected USER_* and GitHub/pod credentials from child environments;
existing test suites still execute code, so use an isolated runner for security
fault scenarios. Ordinary source tests never grant live acceptance.

```sh
python3 scripts/release/smoke.py run --run-dir /persist/artifacts/kyber-1.10-smoke-RUN --case source-go
python3 scripts/release/smoke.py run --run-dir /persist/artifacts/kyber-1.10-smoke-RUN --case source-integration
python3 scripts/release/smoke.py run --run-dir /persist/artifacts/kyber-1.10-smoke-RUN --case source-race
python3 scripts/release/smoke.py run --run-dir /persist/artifacts/kyber-1.10-smoke-RUN --case source-ui
python3 scripts/release/smoke.py run --run-dir /persist/artifacts/kyber-1.10-smoke-RUN --case source-conformance
```

For slow test hosts, `run --case source-go --timeout-seconds 7200` raises the
per-command limit without changing coverage. Set Go's own test timeout separately
(for example `GOFLAGS='-p=1 -timeout=60m'`). The override is bounded to four hours
and saved with the command evidence; it cannot change live probe timeouts.

Each command runs sequentially with a timeout and process-group cleanup. Only
exit results, argv and output hashes are retained; raw output is temporary and
not copied to transcripts/artifacts. Diagnose failures by rerunning the listed
command locally in the isolated runner, with secret-safe output handling.
Helm/tool availability and executable envtest assets are checked before source
execution. Go JSON results must prove the required chart/controller suites
actually ran; skipped chart tests block source acceptance. OpenAPI wire-contract
tests are in source-integration, not the untagged backend preflight.
Review other skipped tests explicitly in candidate CI and attach that review to
candidate-ci. A zero suite exit alone never proves a live case or absent service.

## Execute and record agent-driven cases

Execute **every step** for every listed harness/substrate/state. Use a sanitized
Markdown/JSON observation file per case containing:

- Case ID, run ID, candidate and exact test target; start/end time.
- Chart revision and image digests/native versions relevant to this case.
- Each step's actual result and expected-versus-observed comparison; per-harness
  rows for Claude Code, Codex and Hermes where applicable.
- Before/after served SHA, native state and persistent sentinel/PVC evidence.
- Relevant sanitized screenshot/log excerpts and CI/artifact URLs; faults and
  cleanup observations; no tokens, codes, auth links, raw transcripts or key data.

Record pass only if all substeps passed; otherwise use failed or blocked with
remaining work. No silent `not applicable`: ask for an explicit reviewed scope
revision, update the manifest and start a new ledger. Provider spending and
GitHub repo creation/deletion require the relevant existing authorization.
Human provider consent is not automated; absent consent blocks auth coverage.
Evidence files must remain present and unchanged until approval; the report
checks their hashes. This is an operator/agent attestation ledger, not a security
boundary against a writer who deliberately forges evidence or edits results.

```sh
python3 scripts/release/smoke.py attest \
  --run-dir /persist/artifacts/kyber-1.10-smoke-RUN --case signin \
  --status passed --summary 'All three native recovery flows verified; cleanup confirmed.' \
  --evidence /persist/artifacts/kyber-1.10-smoke-RUN/signin-observations.md
python3 scripts/release/smoke.py report --run-dir /persist/artifacts/kyber-1.10-smoke-RUN
```

Report writes report.json and exits **1** while any case is untested, blocked,
failed or stale; invalid invocation/state exits **2**. All cases passed exits
**0**, meaning ready for operator review, not authorized release approval.
Automated results cannot be overwritten through attest. Missing/tampered
observation files or records from another run/SHA cannot satisfy the gate.

## Candidate changes, approval and cleanup

For a new candidate, review and append every new commit with coverage, update
candidate in the manifest/checklist, and validate against git. Keep previous
runs as historical evidence; create a fresh run. The release workflow tags a
moving main after its preparation PR, so reconcile any new main commits before
approval and inspect the final version-only preparation diff/tag SHA as well.

After evidence review Matt must explicitly approve version and notes before
prepare-release.yml is dispatched. After publication verify image/chart/package
artifacts separately; then follow each installation/host's authorized rollout.
No official release approval, tag, production update or Holocron deployment is
implied by preparing or passing this checklist.

Finish cleanup case before asking for approval. Save only small sanitized
reports, then remove task-owned dependencies/builds/worktrees and cloud fixtures;
verify no uncommitted/unpushed work or underlying disk/pool is left behind.

## Controlled native upstream fixture

`native_fixture.py` serves fixed synthetic Anthropic Messages, OpenAI Responses
and Chat Completions replies for disposable native-client/fault tests. It never
proxies a model, logs request bodies/headers, or accepts a real provider key.
Only the literal `release-smoke-fixture-only` credential is accepted. It reports
fixed synthetic token counts, which are not real provider billing evidence.
Use real native processes and the real Kyber UI; this does not mock the frontend
or substitute for real-account/provider acceptance. Network-policy exceptions
must select only run-owned Agents and the fixture pod/port; clean them up with
the fixture. Do not expose it publicly or point production Agents at it.
