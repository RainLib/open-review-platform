import {
  forwardControlPlaneRequest,
  unavailableControlPlaneResponse,
} from "@/lib/control-plane-proxy";
export const runtime = "nodejs";

export async function POST(
  request: Request,
  { params }: { params: Promise<{ org: string }> },
) {
  const origin = request.headers.get("origin");
  if (
    !origin ||
    URL.parse(origin)?.host !== request.headers.get("host") ||
    request.headers.get("sec-fetch-site") === "cross-site" ||
    request.headers.get("content-type")?.split(";")[0] !== "application/json"
  )
    return new Response(null, { status: 403 });
  const input = await request.json().catch(() => null);
  if (!["pair", "list", "revoke"].includes(input?.action))
    return new Response(null, { status: 400 });
  const upstream = await forwardControlPlaneRequest(
    `/v1/tenants/${encodeURIComponent((await params).org)}/orca-devices`,
    {
      method: "POST",
      body: JSON.stringify(input),
      headers: { "Content-Type": "application/json" },
      signal: request.signal,
    },
  );
  if (!upstream) return unavailableControlPlaneResponse();
  return new Response(await upstream.text(), {
    status: upstream.status,
    headers: {
      "Content-Type": "application/json",
      "Cache-Control": "no-store",
    },
  });
}
