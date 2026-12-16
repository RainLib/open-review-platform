import { forwardControlPlaneRequest, unavailableControlPlaneResponse } from "@/lib/control-plane-proxy";

export const dynamic = "force-dynamic";
export const runtime = "nodejs";
type Context = { params: Promise<{ org: string; parts?: string[] }> };
const uuid = /^[0-9a-f]{8}(?:-[0-9a-f]{4}){3}-[0-9a-f]{12}$/i;

async function forward(request: Request, { params }: Context, method: "GET" | "POST" | "PUT") {
  const { org, parts = [] } = await params;
  const [plan, action, item, retry] = parts;
  const valid = parts.length === 0 ? method !== "PUT"
    : uuid.test(plan) && (
      (parts.length === 1 && method !== "POST") ||
      (parts.length === 2 && method === "POST" && action === "approve") ||
      (parts.length === 4 && method === "POST" && action === "items" && uuid.test(item) && (retry === "retry" || retry === "decision" || retry === "human-evidence"))
    );
  if (!valid) return Response.json({ error: "Unknown work plan operation" }, { status: 404 });
  const write = method !== "GET";
  const path = `/v1/tenants/${encodeURIComponent(org)}/work-plans${parts.map(part => `/${part}`).join("")}`;
  const upstream = await forwardControlPlaneRequest(path, {
    method, body: write ? await request.text() : undefined,
    headers: write ? { "Content-Type": "application/json" } : undefined, signal: request.signal,
  });
  if (!upstream) return unavailableControlPlaneResponse();
  return new Response(upstream.body, {
    status: upstream.status,
    headers: { "Content-Type": upstream.headers.get("Content-Type") ?? "application/json", "Cache-Control": "no-store" },
  });
}

export const GET = (request: Request, context: Context) => forward(request, context, "GET");
export const POST = (request: Request, context: Context) => forward(request, context, "POST");
export const PUT = (request: Request, context: Context) => forward(request, context, "PUT");
