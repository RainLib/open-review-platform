---
name: openreview-work-planner
description: Draft repository-scoped engineering tasks for an Open Review Work Plan or a native Orca Run. Use when asked to split or coordinate work across repositories in a single authorized workspace.
---

# Open Review work planner

Produce a **draft**, with one item per independently reviewable deliverable. If Orca should execute a Work Plan that will publish Issues, use [Orca-governed Work Plan](#orca-governed-work-plan). For a Run that only tracks existing Issues, use [Orca-native mode](#orca-native-mode). Otherwise return the existing Work Plan JSON.

1. Read the intake and the workspace's verified repository catalog. Use the exact `installation_id` and `repository` from that catalog. An operator can find them in **Work plans → Import planner draft → Look up connected repositories and routing IDs**. If no catalog is available, ask for it. Never guess a provider route or use a different workspace.
2. In authorized checkouts, find relevant `AGENTS.md`, architecture notes, ownership, contracts, prior decisions and existing tests. Use durable context as leads, then verify paths and requirements against the current checkout. Preserve explicit constraints; mark unverified assumptions instead of treating them as requirements.
3. Create one item per repository and independently reviewable deliverable. Give each item a stable lower-case key, a concrete outcome, an explicit in/out scope and plain-text, observable acceptance criteria. Point to verified files and contract locations in the scope or description without copying secrets or private notes.
   Put verified paths to tracked constraints, contracts or project skills in optional `context_paths`. Use relative file names within the delivery repository. Record independently released contracts through the existing dependency links and their exact revisions.
4. Add a `depends_on` edge only when a downstream item must wait for verified acceptance of an upstream change. Allow independent items to run in parallel and keep overlap in the same files to a minimum. Acceptance can refer to a reviewed Draft PR or MR; it does not imply merge, artifact publication or deployment. If an upstream milestone is needed, use its optional release_stage (merged, built, published or deployed) with an explicit operator evidence requirement. Never claim that external state is automatically verified. Split such phases into separately approved plans when appropriate.
5. Check for cycles, missing or duplicate item keys, and criteria the downstream tests can actually verify. Generate a single UUID for the draft's `idempotency_key` and retain it on resend and edits. Return strict JSON for the **Work plans** editor or the authenticated draft API. Unless the operator has directly authorized a draft save, return the artifact for review. Never post provider Issues, approve a plan, launch a coding agent or claim that CI passed.

Default new items to `handling: "triage"`: publish the Issue first, then an Owner or Admin decides human, governed automation, or return for clarification. A provider `assignee_id` is a positive decimal user ID for the target instance; an Owner or Admin can select it after publication, separately from any frozen planned assignee. Human selection remains pending until the provider confirms the selected user on the original open Issue; changing the selection does not remove other assignees. A human receipt alone cannot unblock dependants. Require current review, independent CI and an explicit release by a different administrator. Historical drafts that omit `handling` retain governed automation behavior.

When assigning an item to an employee, use `assignee_id` as a decimal string verified for that account on the item's provider instance. Omit it for an unassigned item. If ownership was requested but the account is ambiguous, surface that gap before approval. Assignment routes the native Issue to the employee's inbox; approval and execution still follow the Work Plan.

Use the [schema and example](../../../docs/iter-01/36-work-plans.md). A draft supports 1–12 items and a concurrency limit of 1–8. Preserve the user's language in the plan body unless asked otherwise.

## Orca-governed Work Plan

- Plan as the first Agent in the coordinator's existing native Run. Use the exact `run_…` ID supplied by the coordinator or verified in Orca. Do not create or guess a Run ID from the Issue text.
- Return a single Work Plan draft JSON with top-level `orca_run_id`. Follow the normal authorization, catalog and dependency checks above. Include the known parent Issue URL and verified repository-relative constraint and test paths in the requirement or item descriptions. Do not provide a coordinator handle, server, checkout path, arbitrary command, or credentials in the draft.
- Do not start coding workers or create native Issues from this draft. After Work Plan approval, existing Open Review publication writes the Issues. Approved per-item code attempts go to that Run through the trusted Orca handoff. The coordinator can read progress and handoff receipts in Orca.
- Use this mode for per-repository worktrees. If the intake is a retained parent Issue, include top-level `parent_issue` with the confirmed `analysis_id` and `revision`; it links independent items and may coexist with `orca_run_id`.

## Orca-native mode

- Use the configured Orca project and host setup for each repository. Read its tracked `AGENTS.md`, project skills, test entry points and any parent Issue in scope. Do not guess a project, host or skill.
- Draft the Run objective and one spec per coding task. Include the parent and child Issue links when known, repository, expected source ref, in/out scope, project skill paths and concrete checks. Use Orca's existing Run, Task and Worker records rather than emitting a second Work Plan.
- Draft a separate review task with the actual Draft PR/MR and current head SHA. Release it after the coordinator checks coding evidence. An Orca completion event is not provider CI or approval, and a new Draft head needs a new review.
- Return the draft to the coordinator. Only dispatch, publish or change provider state when the user has authorized that action. When authorized, follow the installed Orca orchestration guide.

## Parent Issues and supporting repositories

- For a retained parent Issue, verify the registered child catalog and put its `analysis_id` and `revision` in `parent_issue`. Each item still has one writable delivery repository and an independent validation and PR/MR. Use `depends_on` for a change that must be accepted before another item starts. Do not use the retired `aggregate` field.
- If the project needs a sibling source such as `../proto`, record the required relative path and contract in the item's constraints. It is a pinned, read-only workspace input, not a delivery item. Ask for independent work in that repo only when the request explicitly changes the dependency itself. Do not choose a clone URL, credential, or unverified revision from Issue text. See [workspace dependencies](../../../docs/iter-01/40-sibling-workspace-dependencies.md).
