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

With `--follow`, the command waits for the original Dispatch and returns the stored plan ID. A terminal failure is reported, and a detected agent input wait returns `needs_input` with the original Dispatch; address it through Orca and resume the same command. Orca coordinator questions may also be answered in the original Run while the command waits. Cancellation after a retained launch receipt is restart-safe: rerun the exact command with the same inputs and state directory. Without `--follow`, the first invocation returns `planning` and later invocations reconcile the same Dispatch.

The bridge checks durable native Dispatch evidence, reads a bounded regular artifact without following symlinks, normalizes and checks it against the request, and freezes the normalized payload before posting to `/v1/tenants/<tenant>/work-plans`. After an uncertain HTTP response, retries use the frozen payload even if the worker artifact disappears; the endpoint's idempotency key prevents a second plan. A confirmed plan ID is saved privately and returned on replay without another HTTP request. Retain the state and original inputs; do not delete or share them across unrelated operators. A lost or invalid launch receipt leaves a durable claim and intentionally blocks further launch; inspect the original Run and resolve operationally rather than starting again. This implementation does not automate reattachment of an unknown Dispatch.

The planner output and requirement are untrusted, so only the selected catalog, pinned Run and key are accepted. The worker may nevertheless interpret hostile text; use a dedicated worktree and agent sandbox, and review the resulting draft before approving it. This command does not ingest webhooks: trusted request submission, webhook authentication/deduplication and process supervision are deployment work still to be supplied. The offline Docker suite also runs this intake against an actual Linux Orca Server with a deterministic model CLI, a registered worktree, and a fixture HTTP endpoint. It verifies the original dispatch and the persisted draft receipt on replay. See [the Linux smoke suite](../../deploy/orca/smoke.sh).
