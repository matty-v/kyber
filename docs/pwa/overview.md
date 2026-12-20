# Kyber PWA — Operator Overview

The Kyber PWA (Fleet Command Console) is the browser-based control surface for a Kyber cluster. It is served by the control-plane binary and authenticated via an API key set on the Settings page.

## Orientation

The sidebar (desktop) and the mobile header show the cluster identifier — `<cluster-name> <version>` (e.g., `kyber-falcon v1.2.0`). Use it as a quick health-check signal: confirm you are on the right cluster and the right build before taking any action. If the identifier shows `version unavailable`, the control-plane API is unreachable. If a new version has been deployed since you opened the tab, a refresh icon appears next to the version — click it to reload.

The full version breakdown (SHA, build date, chart version, substrate) is under **Settings → Health**.

## Navigation

| Destination | Purpose |
|---|---|
| Dashboard | Fleet overview and recent activity |
| Machines | Machine management and terminal access |
| Agents | Agent lifecycle and detail views |
| Settings | Fleet defaults, observability, diagnostics/updates, and API access |

Agent detail groups Observe (Overview, Activity, Shell), Automate (Jobs,
Webhooks), and Configure (General, Comms, Secrets, A2A). Settings groups
Configure (General), Observe (Metrics, Logs, Subscriptions), and System (Health, API access).
Both use a persistent desktop rail and a full-screen mobile menu. Legacy direct
Metrics and Logs routes remain supported. General includes alias/description and runtime settings; Comms configures Telegram, Discord, and Slack.

**Settings → Subscriptions** (`/settings/subscriptions`) shows one card per
provider account that your agents are signed in to: Claude or Codex, the plan,
the sign-in email, and each limit the provider reports (session, weekly, and
any narrower one such as a per-model weekly limit) with its percent used and
reset time in your local time. A bar turns amber from 80% and red at 100%. A
limit shown in grey has reset since the last reading, so its number is out of
date until the next one. The footer lists the agents on the subscription and
the age of the reading, which turns amber after 30 minutes without a new one.
Readings come from Claude Code and Codex agents and the page refreshes every
minute; an
account appears once one of its agents has reported.

An agent's page can also be opened from its Telegram bot: allowed users get a
**Console** menu button in the bot's chat that opens the page inside Telegram.
See [Console button in Telegram](../agents-comms.md#console-button-in-telegram).

## Package

The PWA UI is published as `@matty-v/kyber-pwa-views` on GitHub Packages and consumed by two hosts:

- **`apps/embedded-pwa`** — built into the `kyber` binary (served at the root URL of any kyber-falcon install)
- **`holocron`** — the multi-cluster hub (mounts the package as an npm dependency, one view per cluster)

See `docs/architecture/pwa-views-publish-boundary.md` for the version and publish boundary between the two consumers.
