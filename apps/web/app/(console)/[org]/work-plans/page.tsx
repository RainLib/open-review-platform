import { WorkPlanManager } from "@/components/console/work-plan-manager";
import { getInitializedWorkspaces, type ProviderInstallation } from "@/lib/control-api";
import { forwardControlPlaneRequest } from "@/lib/control-plane-proxy";

export default async function WorkPlansPage({ params }: { params: Promise<{ org: string }> }) {
  const { org } = await params;
  const workspaces = await getInitializedWorkspaces();
  const role = workspaces.find(workspace => workspace.slug === org)?.role;
  const canManage = role === "owner" || role === "admin";
  const response = canManage
    ? await forwardControlPlaneRequest(`/v1/tenants/${encodeURIComponent(org)}/installations?limit=100`).catch(() => undefined)
    : undefined;
  const data: { installations?: ProviderInstallation[] } | undefined = response?.ok ? await response.json() : undefined;
  const installations = (data?.installations ?? [])
    .filter(item => item.active && item.verification_state === "verified")
    .map(({ id, provider, repository_scope }) => ({ id, provider, repository_scope }));
  return <WorkPlanManager org={org} canDraft={canManage || role === "reviewer"} installations={installations} />;
}
