# Local requirement intake

`openreview-orca plan` is an operator-side bridge. With `--follow`, one invocation starts a native Planner in an existing local Orca Run and saves its draft after that same Dispatch succeeds. It does not approve plans or create Issues. Existing Open Review approval and publication gates remain authoritative.

Prepare an existing coordinator Run and its exact coordinator handle, plus a dedicated registered local worktree containing `.agents/skills/openreview-work-planner/SKILL.md` and the repository context the Planner is authorized to inspect. Ensure Orca's selected agent and its model credentials are provisioned in Orca; this bridge does not provision a real model. The exact registered repository catalog and tenant must be obtained from Open Review by the trusted operator. The API independently checks the authenticated user's tenant access, active installation and registered inventory. The request catalog is an exact subset of the route catalog.

Create an operator-owned private state directory (0700), outside the worker worktree. Canonicalize paths (on macOS, `/var` may resolve to `/private/var`). Keep the route and token outside the worktree. Example request JSON:

```json
{"idempotency_key":"8b9c3a4b-7c0d-4ebd-a7f2-bd5f71234001","requirement":"Document the API responses","repositories":[{"installation_id":"8b9c3a4b-7c0d-4ebd-a7f2-bd5f71234002","repository":"team/api"}]}
```

Example operator-owned route JSON (replace every value with the verified local configuration):

```json
{"origin":"https://open-review.example.com","tenant":"acme","run_id":"run_example","coordinator":"term_example","worktree_id":"id:repo-id::/absolute/canonical/worktree","worktree_path":"/absolute/canonical/worktree","agent":"codex","catalog":[{"installation_id":"8b9c3a4b-7c0d-4ebd-a7f2-bd5f71234002","repository":"team/api"}]}
```

To bind an already retained aggregate Issue, add `"parent_issue":{"analysis_id":"<retained-analysis-uuid>","revision":3}` to the trusted request. The caller must supply the requirement and pinned catalog from the intended retained analysis; this command does not retrieve the source snapshot. The worker must return the exact same parent identity and revision, and the authenticated Work Plan endpoint independently verifies the current retained revision and registered members on draft creation and again before approval. No Issue URL or source coordinates are accepted as parent identity.

Run `OPENREVIEW_USER_TOKEN=... openreview-orca plan --follow --request /private/request.json --route /private/route.json --state-dir /private/planner-state --orca /absolute/path/to/orca`. Use an authenticated user bearer token accepted by the existing Work Plan API; the bridge does not pass that token to Orca. For a local HTTP test only, the operator can set `allow_loopback_fixture` to true and use a literal loopback IP origin. Other origins must be HTTPS. Redirects are refused.

Deploy the control API before updating the operator CLI. Before a new launch the CLI posts only the admitted installation and repository pairs to `POST /v1/tenants/{slug}/work-plan-skills` using the operator token. A failed lookup stops launch, including when an older API has no such endpoint. The CLI freezes the ordered response in `skills.json` outside the worktree and binds its digest to the launch marker. Retain this file with the private state. Required plan checks must appear on separate lines in each matching item’s description. Replays validate the snapshot and never select a newer version. Existing pre-upgrade receipts retain their original behavior.

With `--follow`, the command waits for the original Dispatch and returns the stored plan ID. A terminal failure is reported, and a detected agent input wait returns `needs_input` with the original Dispatch; address it through Orca and resume the same command. Orca coordinator questions may also be answered in the original Run while the command waits. Cancellation after a retained launch receipt is restart-safe: rerun the exact command with the same inputs and state directory. Without `--follow`, the first invocation returns `planning` and later invocations reconcile the same Dispatch.

The bridge checks durable native Dispatch evidence, reads a bounded regular artifact without following symlinks, normalizes and checks it against the request, and freezes the normalized payload before posting to `/v1/tenants/<tenant>/work-plans`. After an uncertain HTTP response, retries use the frozen payload even if the worker artifact disappears; the endpoint's idempotency key prevents a second plan. A confirmed plan ID is saved privately and returned on replay without another HTTP request. Retain the state and original inputs; do not delete or share them across unrelated operators. A lost or invalid launch receipt leaves a durable claim and intentionally blocks further launch; inspect the original Run and resolve operationally rather than starting again. This implementation does not automate reattachment of an unknown Dispatch.

The operator pins the catalog, original Run, request key and parent revision. Review the submitted scope before approving Issue publication. The offline Docker suite runs this path against an actual Linux Orca Server, a deterministic model CLI and a fixture HTTP endpoint. Replay returns the same draft and Dispatch. [Linux smoke suite](../../deploy/orca/smoke.sh)

## Opt-in retained Issue intake

`openreview-orca intake` runs a single-account, single-worktree pilot consumer. It does not receive webhooks itself: Open Review must already have authenticated, admitted, and retained the Issue through its existing provider Issue triage pipeline. That pipeline currently requires enabled Issue triage and a configured triage model route. The authenticated provider Issue detail now exposes its retained body only to users with Agent task management access (owner, admin, reviewer).

Configure a dedicated aggregate repository and planner label in a separate operator-owned JSON file:

```json
{"provider":"github","api_base_url":"https://api.github.com","installation_id":"8b9c3a4b-7c0d-4ebd-a7f2-bd5f71234003","repository":"team/aggregate","planner_label":"openreview:plan","batch_size":50}
```

The operator must register this exact aggregate repository and its member repositories in Open Review and restrict the Planner route's `catalog` to those current members. Treat all Issues with this exact label in the configured aggregate repository as parent requirements; generated Open Review children are rejected by their Issue body markers. Do not use a general-purpose repository containing unrelated labelled Issues as the aggregate. Route, source, state, and both credentials belong to the trusted operator; use an Open Review manager's user token and a separate read-only provider token scoped to the configured repository. The provider token is used only for GET requests by the intake process and is not passed to Orca or the Planner. GitHub and GitLab provider API bases must be fixed HTTPS endpoints; the explicit `allow_loopback_fixture` option permits literal-IP HTTP loopback in isolated tests only.

```sh
OPENREVIEW_USER_TOKEN=... OPENREVIEW_PROVIDER_READ_TOKEN=... \
  openreview-orca intake --source /private/aggregate.json --route /private/route.json \
  --state-dir /private/planner-state --orca /absolute/path/to/orca
```

The default interval is 30 seconds. `--once` processes one page, and `--interval` accepts intervals of at least 10 seconds. Each page contains up to `batch_size` entries (maximum 100). After processing a page, the consumer saves the last timestamp and Issue analysis ID under its private state directory. The next scan continues from that position, including after a restart. After the final page, it returns to the most recently updated Issues.

The consumer reloads each candidate through the authenticated Open Review endpoint and checks its current aggregate group and configured catalog. It reads the Issue from the configured provider repository to verify the current planning label, open state, Issue identity, and retained title and body. An employee can add the planning label after opening the Issue. The signed lifecycle event supplies the retained requirement revision. The live provider read supplies the current label and rejects generated child Issues. The consumer repeats these checks before observing the Planner and submitting the draft. The Work Plan API checks the retained revision and group membership during creation and approval. The control API and Issue publisher each re-read the current parent using their configured provider reader. A closed, changed, inaccessible or unlabelled parent blocks approval or publication. Embedded store users must configure the same reader before serving traffic.

A stable key binds tenant, installation, provider, instance, repository, Issue number, retained analysis ID, and revision. The private active claim and original Run/worktree survive service cancellation. The Planner saves its receipt and frozen draft for replay. A per-user registry under `~/.openreview-orca-intake` binds a dedicated worktree to one state directory and serializes its consumers. Run the pilot as a single OS account on one host, using one source, route, and state directory. Give any manual Planner its own worktree. Keep the state and registry across restarts.

When the retained parent has a newer revision, the consumer waits for durable evidence that the original worker has finished before releasing the worktree to the next revision. Its old receipts remain available for inspection. If the worker asks for input, its launch receipt is missing, or the provider source is inaccessible, inspect the original Run and restore access or respond there before restarting. Removal of the planning label during active work blocks submission. To resume the same version, restore the label and restart. To replace the requirement, save the new Issue text, let its verified lifecycle webhook reach Open Review, and restart the consumer.

Plan approval and child Issue publication remain separate actions in Open Review. The PostgreSQL integration test sends a signed webhook twice through the control API, processes the retained parent, and verifies that approval enqueues one child Issue per repository. Additional HTTP fixtures cover late and removed labels, changed requirements, older pages, and replay. The isolated Linux smoke test launches the official Orca Planner with a deterministic model CLI and fixture provider. The resulting draft drives two independent project workers. [Signed webhook integration test](webhook_integration_test.go) · [HTTP integration tests](intake_test.go) · [Linux smoke suite](../../deploy/orca/smoke.sh)
