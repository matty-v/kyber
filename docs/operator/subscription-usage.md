# Subscription usage storage

Kyber can show how full the provider subscription behind an agent is: the
session and weekly limits of a Claude subscription, or the limits of a ChatGPT
subscription used by Codex. To do that it stores, per agent, the latest
reading the agent reports.

## What is stored

When the setting is on, Kyber stores for the agent:

- the **sign-in email** of the subscription account, and its plan when the
  provider reports one;
- each limit the provider reports: its percent used, when it resets, and the
  length of its window.

The account email is stored. Anyone whose API key has `usage:read` and access
to the agent can read it through `GET /api/v1/usage/limits`.

Only the latest reading is kept, for eight days after the last report. No
credentials, dollar costs or token counts are part of it.

## The setting

**Store subscription usage in Kyber** is a per-agent checkbox, on by default.
Agents created before the setting existed count as on.

It appears where you sign an agent in, and on the agent page:

- **Create Agent → Authentication**;
- the sign-in panel on the agent's **Overview** when it needs authorization
  (Claude re-authorize, Codex device login);
- the agent's **Configuration → General → Subscription usage**, which you can
  change at any time without signing in again.

It is shown only for subscription sign-ins on harnesses that report limits:
Claude Code with OAuth, and Codex with a ChatGPT sign-in. Agents on an API key
or a custom inference endpoint have no subscription, so they never show it.

On the agent page the change saves as soon as you tick or untick the box.

## Turning it off

- Kyber deletes the agent's stored reading, including the account email.
- Kyber refuses any further reading from the agent.
- The agent no longer appears under its subscription. If it was the only
  agent on that subscription, the subscription disappears from the page.
- The agent is marked as needing a restart. Until its pod restarts, the
  collector inside the pod may keep asking the provider for usage; Kyber
  refuses and stores nothing. After the restart the collector does not run.

Other agents on the same subscription are not affected: each agent has its
own setting and its own reading.

## Turning it on again

Tick the box. Kyber accepts readings for the agent again. If the agent's pod
was started while the setting was off, restart the agent so its collector
runs; the agent is marked as needing a restart until you do.

## API

The setting is `subscriptionUsage.enabled` on the agent:

```
POST  /api/v1/agents          {"name": "...", ..., "subscriptionUsage": {"enabled": false}}
PATCH /api/v1/agents/{name}   {"subscriptionUsage": {"enabled": false}}
```

Leaving it out on create means on. Agent responses always carry
`subscriptionUsage.enabled`. On the Agent resource it is
`spec.subscriptionUsage.enabled`; an absent field means on.
