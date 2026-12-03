# Native harness sign-in (MAT-221)

## Problem and first delivery

A Claude Code CLI can wait for login while Kyber still reports Running. The
existing reauthorization card is only visible in NeedsAuth, and the recovery
command is buried in More. On phones, selecting a shell URL and pasting into a
terminal is unreliable. The previous native OAuth buttons also called
`window.open` after awaiting PKCE generation, which can lose browser user
activation and be blocked as a popup.

Expose **Sign in** beside the agent header for supported subscription flows,
and **Update API key** for key flows. A running/recoverable agent first shows a
confirmation describing interruption and the paused state. Acceptance uses the
existing lifecycle-admin `force-needs-auth` endpoint, then opens Overview. The
agent remains paused until the existing runtime-specific native form completes.
NeedsAuth agents go directly to Overview without another mutation. Unsupported,
transient and custom-inference routes must not imply this login will repair
those routes. Existing lifecycle menus remain available.

Claude creation and reauthorization share `AuthorizationCodeFields`. It prepares
PKCE before presenting a real HTTPS anchor, retains the Kyber tab while the
provider opens in another tab, provides an associated multiline code field,
and reads the clipboard only on an explicit Paste code gesture. A denied or
missing clipboard API leaves ordinary keyboard paste usable. Start again clears
the code and replaces the PKCE attempt. Navigating between agents/harness modes
clears local credential fields; asynchronous preparation and clipboard responses
must not resurrect canceled attempts. Secrets stay in component memory, not
URLs owned by Kyber, browser storage, telemetry or logs.

No new authentication method, credential endpoint, scope, controller transition,
or token exchange is introduced. Existing exact-Agent authorization, audit,
archive gates, credential ownership, recovery latch and persistence remain the
backend authority. Pausing is deliberate: credential replacement alone would
not reliably reload credentials in a currently running pod.

## Provider boundary

Claude's official remote/container flow returns an authorization code to paste:
https://code.claude.com/docs/en/troubleshoot-install#oauth-login-fails-in-wsl2-ssh-or-containers
A shell-free native form is achievable now. Zero-copy automatic browser callback
is not promised: Kyber has no registered provider callback for arbitrary cluster
and Holocron origins. Do not substitute an unregistered redirect, intercept a
provider page, or reuse another agent's login to simulate this.

The current authentication documentation also describes an absolute login
lifetime and native `loginExpiresAt` reporting in Claude Code 2.1.318+. Refreshing
an access token cannot extend that lifetime:
https://code.claude.com/docs/en/authentication#check-when-a-stored-login-ends
This can explain recurring prompts but is not proven for Matt's incidents.
Native expiry reporting/advance renewal warnings and additional runtime auth
observations need separate evidence and are not implemented by this UI change.

## Harness coverage

| Registered runtime | Native / Kyber route | This change | Validation / limits |
| --- | --- | --- | --- |
| Claude Code | Native CLI browser authorization + remote pasted code; registry authorization-code or Anthropic API key. Baked default 2.1.330; local read-only CLI help 2.1.119 confirms auth login. | Visible entry; shared PKCE fields in create/recover; API-key recovery entry. Existing launcher/resume/images/credential sync unchanged. | Browser/interaction tests; existing exchange API tests remain authoritative. Real human provider consent is an explicit manual check, not claimed by mocked UI tests. |
| Codex | Baked Codex 0.171.0; registry ChatGPT device-code (`codex login --device-auth`) or OpenAI API key. | Same entry/confirmation, existing native device panel or key form. No device-flow/parser/image change. | Per-runtime header action test and existing device panel suite. No claim of a new provider protocol. |
| Hermes | Baked Hermes 0.21.0; Kyber-integrated OpenRouter API key. Native Hermes also supports additional providers, but this change does not add those integrations. | Update API key entry uses its existing native key form. | Per-runtime entry test and existing Hermes/key tests. Do not describe native OAuth as unsupported just because Kyber has not integrated it. |

Version evidence is the three runtime Dockerfile defaults. Hermes native provider evidence: https://hermes-agent.nousresearch.com/docs/user-guide/configuration (auth.json and Nous Portal OAuth).

No model selection or default/latest runtime behavior changes. Runtime descriptors
choose the flow; unknown flows are not offered a recovery button. Persistent
agent files and per-agent credentials remain separate across runtimes.

## Acceptance and delivery

- Recover a Running/Starting CLI login stall without opening Shell.
- Explicitly warn before interrupting a live agent; cancellation does nothing.
- Preserve Codex device-code and Hermes/API-key paths.
- Test PKCE binding, stale clipboard/reset, denied clipboard, wrong-state submit,
  authentication-mode changes, and prefixed Holocron routes.
- Check populated layouts on mobile and desktop in a real browser.
- Build/typecheck/test shared views and embedded host; review PR and CI.
- Publish the shared UI package and update Holocron through their normal delivery
  path before claiming this UI is available in the hosted product. Existing
  control-plane APIs suffice, but production deployment is not part of this PR.
- A human-provider smoke check remains necessary for final OAuth consent.
