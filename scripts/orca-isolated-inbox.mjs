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
Object.assign(task,{mirror:"matched",decision:"",head_sha:"c".repeat(40)});
const current=async()=> (await handlers.get("inbox.personal")({offset:0})).tasks[0];
assert.equal((await current()).handback,undefined);
task.sync_available=true;
assert.equal((await current()).handback,"openreview-orca personal handback "+task.id+" --confirm "+task.head_sha);
task.live_session=task.id;
assert.equal((await current()).handback,undefined);
assert.equal((await current()).command,"openreview-orca personal show "+task.id);
assert.match((await current()).state,/等待双端确认/);
task.live_converged=true;
assert.match((await current()).state,/上次核对一致/);
task.live_conflicts=1;
assert.match((await current()).state,/同步冲突/);
task.live_repository=true;
assert.match((await current()).state,/仓库自动同步/);
Object.assign(task,{live_worker:true,state:"executing",transfer:""});
assert.match((await current()).state,/Worker 协同编辑.*冲突/);
assert.equal((await current()).claim,undefined);
assert.equal((await current()).command,"openreview-orca personal show "+task.id);
delete task.live_worker;
delete task.live_repository;
task.transfer="ready";
delete task.live_session;
Object.assign(task,{worker_available:true,state:"executing",transfer:""});
assert.equal((await current()).command,"openreview-orca personal watch "+task.id+" --repo --worker");
delete task.worker_available;
task.transfer="ready";
console.log("Live polling, convergence, conflict and handback guard passed.");
task.cloud_requested_at="2026-12-16T01:01:00Z";
assert.equal((await current()).handback,undefined);
assert.match((await current()).state,/等待管理员确认回交云端/);
Object.assign(task,{transfer:"cloud",state:"awaiting_approval",decision:"cloud"});
assert.equal((await current()).state,"已交回云端，等待计划审批");
assert.equal((await current()).handback,undefined);
delete task.cloud_requested_at;
console.log("Pinned handback and pending confirmation passed.");
const claims=new Map();
activateWith({panels:{handle:(key,fn)=>claims.set(key,fn)}},async(tool,args)=>{
 assert.equal(tool,"openreview-orca");
 if(args[1]==="list") return {subject:"fixture",tenant:"aaaaaaaa-aaaa-aaaa-aaaa-aaaaaaaaaaaa",tasks:[{...task,state:"received",transfer:""}]};
 assert.deepEqual(args.slice(0,4),["personal","claim",task.id,"1"]);
 return {id:task.id};
});
const page=await claims.get("inbox.personal")({offset:0});
assert.equal(await claims.get("inbox.claim")(page.tasks[0].claim),true);
await assert.rejects(claims.get("inbox.claim")({...page.tasks[0].claim,revision:0}));
console.log("Identity-bound takeover request and invalid revision passed.");

const { createHash } = await import("node:crypto");
const digest = value => createHash("sha256").update(value).digest("hex");
const focused = new Map();
const repository = "forge.example.test:8443/SiteA/team/project";
const branch = "employee/fix";
activateWith({panels:{handle:(key,fn)=>focused.set(key,fn)}},async (tool,args) => {
  if (tool === "orca") throw new Error("No fixture worktree");
  if (tool === "openreview-orca") {
    assert.deepEqual(args,["personal","list","50","--filter",[repository,branch,"19"].map(digest).join(","),"#19"]);
    return { subject:"fixture", tasks:[] };
  }
  assert.equal(tool,"glab");
  if (args[0] === "config") return "engineer";
  const url = args.at(-1);
  const root = url.split("/api/v4/")[0];
  if (url.endsWith("/user")) return {id:4,username:"engineer"};
  const page = root.endsWith("/SiteA") ? 2 : 3;
  assert.ok(url.endsWith("&page=" + page));
  return Array.from({length:30},(_,i) => ({
    state:"opened",id:i+1,iid:i+1,project_id:5,title:"Issue "+(i+1),assignees:[{id:4}],
    web_url:root+"/team/project/-/issues/"+(i+1),
  }));
});
const result = await focused.get("inbox.personal")({
  offset:50, search:"#19", focus:{repository, branch, issues:[
    "https://"+repository+"/-/issues/19", "https://other.example.test/team/project/-/issues/20",
  ]},
});
assert.equal(result.subject,"fixture");
const labs = ["forge.example.test:8443/SiteA", "forge.example.test:8443/site-b"];
const multi = await focused.get("inbox.refresh")({
  github:"", gitlab:labs.join(", "), environment:"local",pages:[1,2,3],
},{panel:{surface:"fixture",contributionId:"fixture",id:"fixture"}});
assert.deepEqual(multi.sources.slice(1).map(s => [s.host,s.status,s.page,s.more,s.issues.length]),
  labs.map((host,i) => [host,"ready",i+2,true,30]));
console.log("Separate instance pages, assignment origins, scoped focus hashes and platform search passed.");
