import assert from "node:assert/strict";
import { activateWith } from "../deploy/orca/task-inbox/src/worker.ts";

const handlers = new Map();
const task = {
  id: "12345678-1234-1234-1234-123456789abc", repository: "local/team",
  revision: 1, origin_number: 19, transfer: "ready", receipt: "report",
  mirror_checked_at: "2026-12-16T01:00:00Z",
};
activateWith({panels: {handle: (key,fn) => handlers.set(key,fn)}}, async (tool,args) => {
  assert.equal(tool,"openreview-orca");
  assert.deepEqual(args,["personal","list","0"]);
  return {subject:"fixture",tasks:[task]};
});
for (const [mirror,decision,label] of [
  ["matched","","已核对，等待验收"],["stale","","核对已过期"],
  ["head_mismatch","","分支或基线不符"],["matched","returned","已退回，请修改后回传"]
]){
  Object.assign(task,{mirror,decision});
  const {tasks:[item]} = await handlers.get("inbox.personal")({offset:0});
  assert.equal(item.state,label+" · "+task.mirror_checked_at);
  assert.equal(item.command,"openreview-orca personal report "+task.id);
}
console.log("Four personal inbox states passed with a synthetic CLI response.");
