import { forwardControlPlaneRequest, unavailableControlPlaneResponse } from "@/lib/control-plane-proxy";

export const dynamic = "force-dynamic";
export const runtime = "nodejs";

async function forward(request: Request, context: { params: Promise<{ org: string }> }, method: "GET" | "PUT") {
  const { org } = await context.params;
  const query = new URL(request.url).searchParams.toString();
  let body: string | undefined;
  if (method === "PUT") {
    body = await request.text();
    try {
      const policy = JSON.parse(body);
      const workflow = policy?.workflow;
      if (workflow && "auto_merge_low_risk" in workflow && (typeof workflow.auto_merge_low_risk !== "boolean" || (workflow.auto_merge_low_risk && (policy.mode !== "manual" || workflow.enabled !== true || workflow.require_criterion_evidence !== true || !Array.isArray(workflow.required_checks) || !workflow.required_checks.some((check: unknown) => typeof check === "string" && check.trim().length > 0))))) {
        return Response.json({ error: "Low-risk auto-merge requires a manual workflow, criterion evidence and named independent CI checks" }, { status: 400 });
      }
    } catch { return Response.json({ error: "Invalid policy JSON" }, { status: 400 }); }
  }
  const upstream = await forwardControlPlaneRequest(
    `/v1/tenants/${encodeURIComponent(org)}/agent-task-policies${query ? `?${query}` : ""}`,
    { method, body, headers: method === "PUT" ? { "Content-Type": "application/json" } : undefined, signal: request.signal },
  );
  if (!upstream) return unavailableControlPlaneResponse();
  return new Response(await upstream.text(), { status: upstream.status, headers: { "Content-Type": "application/json", "Cache-Control": "no-store" } });
}

export const GET = (request: Request, context: { params: Promise<{ org: string }> }) => forward(request, context, "GET");
export const PUT = (request: Request, context: { params: Promise<{ org: string }> }) => forward(request, context, "PUT");
