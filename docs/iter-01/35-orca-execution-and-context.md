# 35 — Optional Orca execution and worktree context

Open Review owns source admission, approved plans, attempt leases, budgets, review and publication. GitHub and GitLab own merge eligibility and the final merge. Orca may open a worktree, launch an Agent and let an operator participate in its session. The Orca worker's success is a candidate, not a verified change or provider approval.

## Execution pilot

The default isolated Codex and Claude workflows are unchanged. The Orca handoff is a development-only, deployment-owned pilot for explicitly named GitHub and GitLab repositories. The ordinary signed adapter start, exact source SHA, source reread, patch scope, secret scan, independent sandbox verifier, branch lease, Draft ownership and publication checkpoint remain in effect. The adapter never runs Orca or shares its provider or model credentials with the Orca process.

1. Build the operator CLI with `go build ./cmd/openreview-orca`. On the Orca host, use the installed CLI matching the runtime. In the operator's Orca coordinator terminal, create a Run and configure the repository's exact Orca registration.
2. In a development adapter with a fixed Docker verifier and verification profiles, set `AGENT_ADAPTER_ORCA_HANDOFF_DIR` to an existing private local directory and `AGENT_ADAPTER_ORCA_REPOSITORIES_FILE` to an absolute JSON file. The array identifies exact repositories by `provider`, `api_base_url` and `repository`. Mount the exchange privately for the adapter and operator, and keep it outside all agent workspaces and verifier volumes.
3. Enable the repository's governed delivery workflow. Approve a new plan through the normal UI/API. After the signed attempt starts and current origin and source checks pass, the adapter writes `<attempt UUID>/ticket.json` under the handoff directory.
4. From the coordinator terminal bound to the configured Orca Run, run `openreview-orca start --attempt-dir "$ATTEMPT_DIR" --routes "$ROUTES"`. The route is operator-owned and maps the full repository identity to the Run and registered Orca repository. An optional `on` names a paired server with its own repository registration and tooling.
5. Use `openreview-orca status --attempt-dir "$ATTEMPT_DIR"` to inspect dispatch outcome, liveness and any observed human input wait separately. Reply to Orca questions or inspect the worker using Orca. If the launch response went missing, find the exact Dispatch in its original Run, then use `openreview-orca recover --attempt-dir "$ATTEMPT_DIR" --dispatch "$DISPATCH_ID"`. Never treat a lost response as permission to launch again.
6. After the exact Orca Dispatch reports success, verify the checkout is at the ticket's base SHA. In that worktree, use `git add -N -- <new files>` for reviewed new paths and export `git diff --binary --no-ext-diff --no-textconv HEAD` to a private patch file outside the worktree. Then run `openreview-orca import --attempt-dir "$ATTEMPT_DIR" --patch "$PATCH_FILE"`. Import uses a bounded, digest-bound handoff. The adapter applies it in a separate clone at the frozen SHA and independently validates the patch and runs the fixed verifier before publication.

An example operator route file follows. The adapter repository allowlist contains only the first three fields of each row.

```json
[
  {
    "provider": "github", "api_base_url": "https://api.github.com", "repository": "team/review",
    "run_id": "run_example", "orca_repository_id": "github-orca-repo-id"
  },
  {
    "provider": "gitlab", "api_base_url": "https://gitlab.example/api/v4", "repository": "team/review",
    "run_id": "run_example", "orca_repository_id": "gitlab-orca-repo-id", "on": "paired-node"
  }
]
```

Repeated starts return an existing receipt and repeated identical imports do not overwrite it. The adapter does not accept a candidate after the attempt's deadline or cancellation. A canceled adapter lease does not itself prove a separate Orca process exited. Inspect the original Dispatch in Orca before approving another attempt. The existing fixed sandbox may perform bounded verifier repairs. Review-driven repair stays on the same owned Draft; the pilot may use a new Orca worktree for the new approved attempt. It does not automate remote artifact transfer, cross-node failover, same-physical-worktree reuse after publication, or merge.

### Verification and release boundary

A local Orca 1.4.278 smoke run created a dedicated worktree at the exact pinned SHA, executed Codex, observed a durable `worker_done` receipt, replayed the same launch receipt, and imported the exported patch with the matching SHA-256. This was a disposable local task, not a provider Issue or Draft publication. GitHub and GitLab source/target and exact-head review behavior must be checked with both providers in the eventual live pilot, including a real operator hold and reconnect. A paired server and production isolation/approval binding must be verified before expanding this pilot.

## Native Issue and review evidence

An admitted source is identified by provider, API instance, repository, Issue number and revision. GitHub Issues deliver to GitHub PRs and GitLab Issues deliver to GitLab MRs in the same admitted repository. A stale source revision cannot authorize delivery, and replaying the same event does not queue another task.

Agent Work shows each original criterion as passed, failed or missing evidence. The PR/MR summary publishes only criterion ordinals and states, and links back to the authenticated evidence view. These results are separate from technical findings and human acceptance.

Agent acceptance requires a fresh independent CI snapshot for the exact PR/MR and head SHA. GitHub uses Check Run associations for the PR. GitLab uses MR-scoped pipelines and their jobs. Statuses without an exact association and Open Review's own status do not qualify. Older snapshots without the explicit binding must be refreshed before acceptance. Neither the review nor the acceptance receipt merges the change. [GitHub Check Runs](https://docs.github.com/en/rest/checks/runs#list-check-runs-for-a-git-reference) · [GitLab MR pipelines](https://docs.gitlab.com/api/merge_requests/#list-merge-request-pipelines)

The combined branch passed the Go suite with migrations applied to an isolated PostgreSQL database. The regression fixtures cover GitHub and GitLab Issue admission, replay/instance separation, exact-head review and CI evidence, a GitLab credential lease after distinct-author approval, and rejection of evidence from another Draft. The frontend workflow tests, type check, lint, and translation checks passed against the same frontend source.

## Repository context and task pickup proposal

pstack is a reference for reusable engineering skills, not for the source of truth. Its `recall`, `reflect` and `correct` patterns fit this pipeline as read, propose and enforce. Keep any first skills small and local. Do not import upstream autopilot, merge, worktree cleanup or model routing defaults into production.

| Context | Ownership and lookup |
| --- | --- |
| Repository map | A short versioned `AGENTS.md` links to the exact provider, execution, review and test entry points. Use repository-relative paths and verify them at the task's source SHA. |
| Task pickup | A private, versioned task brief links the provider/API instance/repository/Issue, approved plan digest and criteria, source SHA, current PR/MR head, worktree/dispatch identifiers, remaining scope, evidence and next owner/action. Durable data belongs to the task record and artifacts, not the agent's chat or a personal memory store. |
| Enforcement | Owners review proposed rule changes. Hard constraints go into existing admission, checkout, sandbox, verification or provider checks. Skills explain how to find and apply them, but never grant new capabilities. |

Start with an English-language repository skill for starting and resuming work. Test cold pickup with a fresh agent that receives only the task ID, then verify it finds the correct source, paths, latest Draft SHA and next step without the original chat. Test a stale SHA and a conflicting instruction too. Add reflection after delivery as a suggested, evidence-backed rule update, not a write to the approved rules.

References: [Orca's version-pinned worker launcher](https://github.com/stablyai/orca/blob/v1.4.278/src/cli/orchestration/workers/worker-launch-handler.ts), [Remote Orca Servers](https://orca.dev/docs/remote-servers), [pstack recall](https://github.com/backnotprop/pstack/blob/main/skills/recall/SKILL.md), [pstack correct](https://github.com/backnotprop/pstack/blob/main/skills/correct/SKILL.md).
