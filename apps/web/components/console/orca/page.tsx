import {
  getSkillConsole,
  getAgentTaskData,
  getConsoleTask,
  getConsoleNodes,
  getWorkspaceDirectory,
  getMemberData,
  getNotificationData,
  type TaskQueue,
} from "@/lib/control-api";
import { Governance } from "./governance";
import { Tasks } from "./tasks";
import { configuredPublicControlPlaneURL } from "@/lib/public-control-plane-url";
import { Operations } from "./operations";

export async function OrcaPage({
  org,
  query,
  waiting,
}: {
  org: string;
  query: { task?: string; cursor?: string; view?: string; filter?: string; devices?: string };
  waiting: TaskQueue;
}) {
  const view = typeof query.view === "string" ? query.view : "";
  if (view === "governance") {
    const [data, nodes] = await Promise.all([
      getSkillConsole(org),
      getConsoleNodes(org),
    ]);
    return (
      <Governance
        key={org}
        org={org}
        data={data ? { ...data, nodes } : undefined}
      />
    );
  }
  const task = typeof query.task === "string" ? query.task : undefined;
  const cursor = typeof query.cursor === "string" ? query.cursor : undefined;
  if (
    [
      "workspace",
      "people",
      "routes",
      "callback",
      "nodes",
      "bots",
      "runtime",
      "policy",
    ].includes(view)
  ) {
    const [directory, members, notifications, nodes, data] = await Promise.all([
      view === "workspace" ? getWorkspaceDirectory() : undefined,
      ["workspace", "people"].includes(view) ? getMemberData(org) : undefined,
      ["workspace", "people", "routes", "callback"].includes(view)
        ? getNotificationData(org)
        : undefined,
      ["workspace", "nodes", "policy"].includes(view)
        ? getConsoleNodes(org)
        : undefined,
      ["workspace", "policy", "nodes"].includes(view)
        ? getAgentTaskData(org)
        : undefined,
    ]);
    return (
      <Operations
        key={org + view}
        {...{ org, view, directory, members, notifications, nodes, data }}
      />
    );
  }
  const data = await getAgentTaskData(
    org,
    task,
    cursor,
    query.filter === "delivery" ? "delivery" : waiting,
  );
  const first = data.tasks.find(
    (t) =>
      query.filter !== "delivery" ||
      t.flow?.action === "accept" ||
      t.flow?.action === "review",
  );
  if (!task && first) data.selected = await getConsoleTask(org, first.id);
  // Never apply a control to a fallback task after a missing or stale deep link.
  if (task && data.selected?.task.id !== task) data.selected = undefined;
  return (
    <Tasks
      key={[org, waiting, cursor, view, query.filter].join("/")}
      {...{ org, data, waiting, view }}
      explicit={!!task}
      devicesOpen={query.devices === "1"}
      publicAPI={configuredPublicControlPlaneURL()}
      delivery={query.filter === "delivery"}
    />
  );
}
