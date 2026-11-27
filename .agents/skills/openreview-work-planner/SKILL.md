---
name: openreview-work-planner
description: Convert a product request into an Open Review Work Plan containing one native Issue per engineering deliverable. Use only when asked to split, route, or coordinate work across repositories in a single authorized workspace.
---

# Open Review work planner

Produce an editable Work Plan **draft**. Work Plans coordinate independent engineering Issues across repositories. The platform manages approval, publication, CI and acceptance.

1. Read the intake and the workspace's verified repository catalog. Use the exact `installation_id` and `repository` from that catalog. An operator can find them in **Work plans → Import planner draft → Look up connected repositories and routing IDs**. If no catalog is available, ask for it. Never guess a provider route or use a different workspace.
2. In authorized checkouts, find relevant `AGENTS.md`, architecture notes, ownership, contracts, prior decisions and existing tests. Use durable context as leads, then verify paths and requirements against the current checkout. Preserve explicit constraints; mark unverified assumptions instead of treating them as requirements.
3. Create one item per repository and independently reviewable deliverable. Give each item a stable lower-case key, a concrete outcome, an explicit in/out scope and plain-text, observable acceptance criteria. Point to verified files and contract locations in the scope or description without copying secrets or private notes.
4. Add a `depends_on` edge only when a downstream item must wait for verified acceptance of an upstream change. Allow independent items to run in parallel and keep overlap in the same files to a minimum. Acceptance can refer to a reviewed Draft PR or MR; it does not imply merge, artifact publication or deployment. If an item needs one of those, surface that as an unresolved prerequisite and do not imply this gate can verify it. Split such phases into separately approved plans when appropriate.
5. Check for cycles, missing or duplicate item keys, and criteria the downstream tests can actually verify. Generate a single UUID for the draft's `idempotency_key` and retain it on resend and edits. Return strict JSON for the **Work plans** editor or the authenticated draft API. Unless the operator has directly authorized a draft save, return the artifact for review. Never post provider Issues, approve a plan, launch a coding agent or claim that CI passed.

Use the [schema and example](../../../docs/iter-01/36-work-plans.md). A draft supports 1–12 items and a concurrency limit of 1–8. Preserve the user's language in the plan body unless asked otherwise.

## Shared workspace from a parent Issue

Use this mode only when the requested repositories must be edited and tested together. Read the retained parent Issue's analysis ID and current revision, and the authorized parent-to-child registry in [Aggregate Work Plans](../../../docs/iter-01/37-aggregate-work-plans.md). Include the top-level `aggregate` object containing `analysis_id` and `revision`. Pick 2–4 distinct registered child repositories, set concurrency to at least their count, and keep `depends_on` empty for the shared execution. Use the directory names expected by the deployment-owned joint verifier as the item keys. Do not draft a parent repository code change unless it is a separate, later plan. State why this change must be tested together, and retain each repository's own acceptance criteria.
