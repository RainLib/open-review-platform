import { WorkPlanManager, type AggregateDraftOrigin } from "@/components/console/work-plan-manager";
import { getInitializedWorkspaces, type ProviderInstallation, type ProviderIssueAnalysisDetail } from "@/lib/control-api";
import { forwardControlPlaneRequest } from "@/lib/control-plane-proxy";

const uuid = /^[0-9a-f]{8}(?:-[0-9a-f]{4}){3}-[0-9a-f]{12}$/i;

async function loadAggregateOrigin(org: string, id: string): Promise<AggregateDraftOrigin | undefined> {
  if (!uuid.test(id)) return undefined;
  const tenant = `/v1/tenants/${encodeURIComponent(org)}`;
  const response = await forwardControlPlaneRequest(`${tenant}/provider-issues/${encodeURIComponent(id)}`).catch(() => undefined);
  if (!response?.ok) return undefined;
  const issue: ProviderIssueAnalysisDetail = await response.json();
  const query = new URLSearchParams({ installation_id: issue.installation_id, repository: issue.repository });
  const catalog = await forwardControlPlaneRequest(`${tenant}/work-plan-repository-groups?${query}`).catch(() => undefined);
  const data: { members?: AggregateDraftOrigin["members"] } | undefined = catalog?.ok ? await catalog.json() : undefined;
  return { analysis_id: issue.id, revision: issue.revision, repository: issue.repository, issue_number: issue.issue_number, title: issue.title,
    members: data?.members ?? [] };
}

export default async function WorkPlansPage({ params, searchParams }: { params: Promise<{ org: string }>; searchParams: Promise<{ parent?: string }> }) {
  const [{ org }, query] = await Promise.all([params, searchParams]);
  const workspaces = await getInitializedWorkspaces();
  const role = workspaces.find(workspace => workspace.slug === org)?.role;
  const canManage = role === "owner" || role === "admin";
  const canDraft = canManage || role === "reviewer";
  const [response, origin] = await Promise.all([
    canManage ? forwardControlPlaneRequest(`/v1/tenants/${encodeURIComponent(org)}/installations?limit=100`).catch(() => undefined) : undefined,
    canDraft && typeof query.parent === "string" ? loadAggregateOrigin(org, query.parent) : undefined,
  ]);
  const data: { installations?: ProviderInstallation[] } | undefined = response?.ok ? await response.json() : undefined;
  const installations = (data?.installations ?? [])
    .filter(item => item.active && item.verification_state === "verified")
    .map(({ id, provider, repository_scope }) => ({ id, provider, repository_scope }));
  return <WorkPlanManager org={org} canDraft={canDraft} installations={installations} origin={origin} />;
}
