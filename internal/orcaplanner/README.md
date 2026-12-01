# Local requirement intake

`openreview-orca plan` is an operator-side, two-stage bridge. It starts one native Planner in an existing local Orca Run, and the same command later reconciles that Dispatch and saves a draft. It does not approve plans or create Issues. Existing Open Review approval and publication gates remain authoritative.

Prepare an existing coordinator Run and its exact coordinator handle, plus a dedicated registered local worktree containing `.agents/skills/openreview-work-planner/SKILL.md` and the repository context the Planner is authorized to inspect. Ensure Orca's selected agent and its model credentials are provisioned in Orca; this bridge does not provision a real model. The exact registered repository catalog and tenant must be obtained from Open Review by the trusted operator. The API independently checks the authenticated user's tenant access, active installation and registered inventory. The request catalog is an exact subset of the route catalog.

Create an operator-owned private state directory (0700), outside the worker worktree. Canonicalize paths (on macOS, `/var` may resolve to `/private/var`). Keep the route and token outside the worktree. Example request JSON:

```json
{"idempotency_key":"8b9c3a4b-7c0d-4ebd-a7f2-bd5f71234001","requirement":"Document the API responses","repositories":[{"installation_id":"8b9c3a4b-7c0d-4ebd-a7f2-bd5f71234002","repository":"team/api"}]}
```

Example operator-owned route JSON (replace every value with the verified local configuration):

```json
{"origin":"https://open-review.example.com","tenant":"acme","run_id":"run_example","coordinator":"term_example","worktree_id":"id:repo-id::/absolute/canonical/worktree","worktree_path":"/absolute/canonical/worktree","agent":"codex","catalog":[{"installation_id":"8b9c3a4b-7c0d-4ebd-a7f2-bd5f71234002","repository":"team/api"}]}
```

Run `OPENREVIEW_USER_TOKEN=... openreview-orca plan --request /private/request.json --route /private/route.json --state-dir /private/planner-state --orca /absolute/path/to/orca`. Use an authenticated user bearer token accepted by the existing Work Plan API; the bridge does not pass that token to Orca. For a local HTTP test only, the operator can set `allow_loopback_fixture` to true and use a literal loopback IP origin. Other origins must be HTTPS. Redirects are refused.

The first call returns `planning`. After the Planner reports success, invoke the identical command again; it checks durable native Dispatch evidence, reads the strict JSON artifact in the pinned worktree, normalizes and checks it against the intake, freezes the normalized payload, and posts to `/v1/tenants/<tenant>/work-plans`. A lost HTTP response can be retried against the existing server idempotency key, with the same frozen payload. State and original inputs must be retained; do not delete or share them across unrelated operators. A lost or invalid launch receipt leaves a durable claim and intentionally blocks further launch; inspect the original Run and resolve operationally rather than starting again. This implementation does not automate reattachment of an unknown Dispatch.

The planner output and requirement are untrusted, so only the selected catalog, pinned Run and key are accepted. The worker may nevertheless interpret hostile text; use a dedicated worktree and agent sandbox, and review the resulting draft before approving it. This command does not ingest webhooks or continuously watch workers: trusted request submission, webhook authentication/deduplication and scheduler/provisioning are deployment work still to be supplied. The included HTTP/CLI fixture does not prove a real model or live Orca launch.
