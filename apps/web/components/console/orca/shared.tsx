"use client";
import { createContext, useContext, useEffect } from "react";
import { useRouter } from "next/navigation";
import { useUiLanguage } from "../ui-language-context";
import type { AgentTask, AgentTaskDetail } from "@/lib/control-api";
import { nextStep, taskLane, taskTrace } from "@/lib/agent-flow";
import { formatTime } from "@/lib/format";
import { Check, MessageCircleQuestion } from "lucide-react";

export const OrcaRole = createContext<string | undefined>(undefined);
export function useAdmin() {
  const role = useContext(OrcaRole);
  return role === "admin" || role === "owner";
}
export function useCopy() {
  const zh = useUiLanguage() === "zh-CN";
  return (cn: string, en: string) => (zh ? cn : en);
}
export function useRefresh(active: boolean) {
  const router = useRouter();
  useEffect(() => {
    if (!active) return;
    const refresh = () => {
      if (document.visibilityState === "visible") router.refresh();
    };
    const id = setInterval(refresh, 12000);
    document.addEventListener("visibilitychange", refresh);
    return () => {
      clearInterval(id);
      document.removeEventListener("visibilitychange", refresh);
    };
  }, [active, router]);
}
export function Tag({ children, tone = "green" }: { children: React.ReactNode; tone?: string }) {
  return <span className={"oq-tag " + tone}>{children}</span>;
}
export function Person({ name }: { name?: string }) {
  const tr=useCopy();
  const display = name && /^[a-zA-Z0-9_+/=-]{30,}$/.test(name) ? tr("工作区成员","Workspace member") : name;
  return name ? (
    <span className="oq-person" title={name}>
      <b>{display?.slice(0, 1).toUpperCase()}</b>
      <span>{display}</span>
    </span>
  ) : (
    <>—</>
  );
}
export function taskName(t: AgentTask) {
  return (
    t.flow?.title?.replace(/^Implement the verified request: */,"") ||
    (t.origin_kind === "issue" ? "Issue" : t.origin_kind === "campaign" ? "Campaign" : "PR/MR") +
      " #" +
      t.origin_number
  );
}
export function TaskRef({ task: t }: { task: AgentTask }) {
  return (
    <code>
      {t.repository}　#{t.origin_number}
    </code>
  );
}
export function State({ task: t }: { task: AgentTask }) {
  const zh = useUiLanguage() === "zh-CN",
    f = t.flow,
    k = f?.action,
    lane = taskLane(t);
  const labels = {
    answer: "待答复",
    approve: "待审批",
    plan: "待计划",
    handoff: "待接管",
    reconcile: "待交接",
    accept: "待验收",
    review: "待复审",
    expired: "已超时",
    investigate: "待排查",
    clarify: "待澄清",
    merge: "待授权",
    merge_check: "待核对",
  };
  const names = {
    queue: ["待调度", "Queued"],
    human: ["待人工", "Needs input"],
    active: ["执行中", "Running"],
    delivery: ["交付中", "Delivery"],
    closed: ["已结束", "Closed"],
  };
  const label = f?.escalated_at
    ? zh
      ? "已升级"
      : "Escalated"
    : k
      ? zh
        ? labels[k]
        : nextStep(t, false)?.label
      : names[lane][zh ? 0 : 1];
  return (
    <Tag
      tone={
        f?.escalated_at || k === "expired"
          ? "red"
          : k === "accept"
            ? "purple"
            : lane === "human"
              ? "gold"
              : lane === "active"
                ? "blue"
                : lane === "closed"
                  ? "green"
                  : "purple"
      }
    >
      {label}
    </Tag>
  );
}
export function Progress({ detail: d }: { detail: AgentTaskDetail }) {
  const tr = useCopy(),
    events = taskTrace(d, true),
    last = Math.max(0, ...events.map((e) => e.step));
  const step = d.task.flow?.action === "approve" ? 1 : d.task.flow?.action === "answer" ? 2 : last;
  return (
    <ol className="oq-progress">
      {tr("接收 计划 执行 交付 复审 合并", "Intake Plan Run Draft Review Merge")
        .split(" ")
        .map((v, i) => {
          const seen = events.some((e) => e.step === i),
            done = seen && (i < step || (i === 5 && d.merge?.state === "merged"));
          return (
            <li key={v} className={done ? "done" : i === step ? "now" : ""}>
              <b>{done ? <Check size={14} /> : i + 1}</b>
              {v}
            </li>
          );
        })}
    </ol>
  );
}
export function Question({ detail: d }: { detail: AgentTaskDetail }) {
  const tr = useCopy(),
    lang = useUiLanguage(),
    q = d.attempts[0]?.orca_question;
  if (!q || q.state !== "open" || d.task.flow?.action !== "answer") return null;
  return (
    <div className="oq-question">
      <strong>
        <MessageCircleQuestion />
        {tr("需要业务确认", "Decision needed")}
      </strong>
      <p>{q.question}</p>
      <small>
        {tr("答复截止", "Reply by")}　{formatTime(q.expires_at, lang)}
      </small>
    </div>
  );
}
export function Notice({ children }: { children: React.ReactNode }) {
  return (
    <div className="oq-notice" role="status">
      {children}
    </div>
  );
}
export function Empty({ children }: { children: React.ReactNode }) {
  return (
    <p className="oq-empty" role="status">
      {children}
    </p>
  );
}
