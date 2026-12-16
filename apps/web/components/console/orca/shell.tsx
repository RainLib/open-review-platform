"use client";
import Link from "next/link";
import { useSearchParams } from "next/navigation";
import {
  PanelsTopLeft,
  Inbox,
  Workflow,
  Server,
  Users,
  Bot,
  BellRing,
  Moon,
  Sun,
  Settings,
  Building2,
  ChevronsUpDown,
  Search,
  Bell,
  CircleUserRound,
  Languages,
  ArrowLeft,
  LogOut,
  GitPullRequest,
} from "lucide-react";
import { useUiLanguage } from "../ui-language-context";
import "./orca.css";
import { OrcaRole } from "./shared";

export function OrcaShell({
  org,
  title,
  role,
  theme,
  cycleTheme,
  search,
  changeLanguage,
  modal,
  children,
}: {
  org: string;
  title: string;
  role?: string;
  theme: string;
  cycleTheme: () => void;
  search: () => void;
  changeLanguage: (l: string) => void;
  modal: boolean;
  children: React.ReactNode;
}) {
  const zh = useUiLanguage() === "zh-CN",
    params = useSearchParams(),
    view = params.get("view") || "",
    mine = params.get("waiting") === "mine";
  const root = "/" + encodeURIComponent(org),
    base = root + "/agent-work";
  const rail = [
    ["", PanelsTopLeft, zh ? "任务中心" : "Tasks"],
    ["mine", Inbox, zh ? "我的待办" : "My inbox"],
    ["policy", Workflow, zh ? "分发策略" : "Policy"],
    ["bots", Bot, zh ? "Bot 连接" : "Bots"],
    ["nodes", Server, zh ? "执行节点" : "Nodes"],
    ["people", Users, zh ? "成员与身份" : "Members"],
    ["routes", BellRing, zh ? "消息路由" : "Routing"],
  ] as const;
  const where = (key: string) =>
    base + (key === "mine" ? "?waiting=mine" : key ? "?view=" + key : "");
  const current =
    view === "runtime"
      ? "nodes"
      : view === "governance"
        ? "policy"
        : view === "callback"
          ? "routes"
          : rail.some((r) => r[0] === view) && view
            ? view
            : view === "workspace"
              ? view
              : mine
                ? "mine"
                : "";
  const area =
    current === "policy"
      ? "policy"
      : ["", "mine"].includes(current)
        ? ""
        : "nodes";
  const Theme = theme === "dark" ? Sun : Moon;
  return (
    <div className="oq" inert={modal}>
      <a href="#main-content" className="sr-only focus:not-sr-only">
        {zh ? "跳至内容" : "Skip to content"}
      </a>
      <header className="oq-top">
        <Link className="oq-logo" href={root + "/home"}>
          <svg
            width="31"
            height="28"
            viewBox="0 0 28 26"
            fill="none"
            stroke="var(--ls-accent)"
            strokeWidth="2.5"
          >
            <path d="M3 9 A12 12 0 0 1 25 9 M3 17 A12 12 0 0 0 25 17 M1 13 H7 A7 7 0 0 1 21 13 H27 M7 13 A7 7 0 0 0 21 13" />
          </svg>
          Open Review
        </Link>
        <Link href={where("workspace")} className="oq-org">
          <Building2 />
          <strong>{title}</strong>
          <ChevronsUpDown size={14} />
        </Link>
        <nav>
          {[
            ["", "Review"],
            ["policy", "Policy"],
            ["nodes", "Operate"],
          ].map(([k, v]) => (
            <Link
              key={k}
              aria-current={area === k ? "page" : undefined}
              href={where(k)}
            >
              {v}
            </Link>
          ))}
        </nav>
        <button
          className="oq-search"
          onClick={search}
          aria-label={zh ? "搜索" : "Search"}
        >
          <Search />
          <span>{zh ? "搜索页面、工作区" : "Find pages and workspaces"}</span>
          <kbd>⌘ K</kbd>
        </button>
        <Link href={where("mine")} aria-label={zh ? "个人待办" : "Inbox"}>
          <Bell />
        </Link>
        <details className="oq-account">
          <summary>
            <CircleUserRound size={24} />
            <span>
              {zh
                ? (
                    {
                      owner: "负责人",
                      admin: "管理员",
                      reviewer: "开发人员",
                      viewer: "访客",
                    } as Record<string, string>
                  )[role || ""] || role
                : role}
            </span>
          </summary>
          <div className="oq-panel">
            <Link href={root + "/home"}>
              <ArrowLeft />
              {zh ? "返回工作台" : "Back to home"}
            </Link>
            <Link href={where("advanced")}>
              <Settings />
              {zh ? "高级控制台" : "Advanced controls"}
            </Link>
            <button onClick={cycleTheme}>
              <Theme />
              {zh ? "主题" : "Theme"} · {theme}
            </button>
            <button onClick={() => changeLanguage(zh ? "en" : "zh-CN")}>
              <Languages />
              {zh ? "English" : "简体中文"}
            </button>
            <Link href="/workspaces">
              <Building2 />
              {zh ? "全部工作区" : "All workspaces"}
            </Link>
            <form action="/api/auth/logout" method="post">
              <button>
                <LogOut />
                {zh ? "退出" : "Sign out"}
              </button>
            </form>
          </div>
        </details>
      </header>
      <aside className="oq-rail">
        {rail.map(([k, I, l]) => (
          <Link
            key={k}
            title={l}
            aria-label={l}
            href={where(k)}
            aria-current={current === k ? "page" : undefined}
          >
            <I />
          </Link>
        ))}
        <button
          onClick={cycleTheme}
          title={theme}
          aria-label={zh ? "切换主题" : "Switch theme"}
        >
          <Theme />
        </button>
        <Link
          href={where("workspace")}
          aria-label={zh ? "工作区设置" : "Workspace settings"}
          aria-current={current === "workspace" ? "page" : undefined}
        >
          <Settings />
        </Link>
      </aside>
      <main id="main-content" tabIndex={-1}>
        <OrcaRole.Provider value={role}>{children}</OrcaRole.Provider>
      </main>
      <nav className="oq-mobile">
        {(
          [
            ["", "Review", GitPullRequest],
            ["mine", "Issues", Inbox],
            ["policy", "Policy", Workflow],
            ["nodes", "Operate", Server],
          ] as const
        ).map(([k, v, I]) => (
          <Link
            key={k}
            href={where(k)}
            aria-current={(area || current) === k ? "page" : undefined}
          >
            <I />
            {v}
          </Link>
        ))}
      </nav>
    </div>
  );
}
