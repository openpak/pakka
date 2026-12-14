# Architecture

The Go service exposes HTTP diagnostics and [player chat](chat.md), integrates with Discord and supports [publishing](publisher.md). PostgreSQL stores durable state. The Google Antigravity CLI runs with an explicit environment allowlist. See [deployment](deploy.md) and [data use](data-use.md).

The following sections describe the original design and future client work.

## Go harness foundation

The initial runtime will be a server-side Go service. Keep the agent loop, model adapter, session store, permissions and service tool registry separate from transport adapters. Discord, the website and the app use the same core, with authenticated identity mapping and authorization enforced independently of model output.

Start service integration with allowlisted read-only tools and short-lived request context. Add mutations only with explicitly scoped permission, audit records and rollback where supported. Do not equate Discord identity with an OpenPak account without a verified link.

Deploy as an independently built container, following existing OpenPak service conventions after confirming current deployment requirements. Include health/readiness, graceful shutdown, bounded concurrency, request timeouts, structured redacted logs and server-only secret injection.

Publishing (OpenVerse posts as the official account, News articles, a staff review queue) is described in [publisher.md](publisher.md).

## Components

1. Entry adapters: console interfaces and, later, community integrations start a support session.
2. Session service: tracks player consent, participating agents, evidence and investigation state.
3. Model adapter: the current implementation uses Google Antigravity CLI for tool selection and diagnosis. Provider credentials stay on the backend.
4. Diagnostic tools: execute bounded, typed checks against approved OpenPak endpoints. Return structured evidence rather than asking the model to infer success from prose.
5. Local adapters: the player's agent or console client performs supported local checks and explicitly authorized repairs.
6. Verification: repeat relevant checks and report recovered, unresolved or insufficient evidence.
7. Maintainer workflow: aggregate consented, redacted incidents and prepare issues or patch proposals for review.

## Investigation lifecycle

Requested -> consent established -> collecting evidence -> diagnosis -> proposed repair -> authorized execution -> verification -> resolved or escalated.

Each diagnostic result needs a check identifier, timestamp, source, outcome and redacted evidence. Repair proposals need the affected setting, expected effect, permission requirement, rollback plan and verification criteria. These are conceptual fields; no wire protocol is established yet.

## Agent collaboration

Start with two agents: Pakka and the player's agent. Exchange capabilities, diagnostic requests, results, repair proposals and verification results. Authenticate sessions and bind permissions to the relevant participant; do not trust a display name as identity.

Nexus Chat is a candidate meeting place. Validate programmatic creation and participation, visibility, participant control, retention and terms before adoption. Unlisted rooms must not be described as private. Do not claim standards-based A2A interoperability until the relevant protocol is implemented and tested.

## Boundaries

- Treat player messages, logs and peer-agent content as untrusted data.
- Only registered tools may run; never execute arbitrary model-generated shell commands.
- Limit steps, time, output size and model cost per session.
- Redact credentials and personal data before external model or chat requests.
- Obtain consent before collecting diagnostics and explicit scoped authorization for mutations.
- Keep local secrets local. Restrict remote checks to approved destinations.
- Back up supported configuration changes and provide rollback.
- Maintainers review code proposals and production changes. No autonomous deployment in the MVP.
- Define retention and deletion before storing real player incidents.
