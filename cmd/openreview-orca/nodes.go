package main

import "html/template"

// A private, offline snapshot. Operator actions still require access to the
// trusted delivery host. Never render workspace paths or coordinator handles.
var nodeView = template.Must(template.New("nodes").Parse(`<!doctype html>
<html lang="zh-CN"><meta charset="utf-8"><meta name="viewport" content="width=device-width, initial-scale=1">
<title>Orca 节点池 · Open Review</title>
<style>
body{margin:4vw auto;max-width:1160px;padding:0 20px;background:#f2f6fa;color:#172e45;font:15px/1.6 system-ui}
header,section,footer{display:flex;justify-content:space-between;align-items:center;gap:12px;flex-wrap:wrap}
h1,h2,p{margin:0}small,dt,footer{color:#4a6379}main{display:grid;grid-template-columns:repeat(auto-fit,minmax(min(100%,435px),1fr));gap:20px;margin:24px 0}
article,aside{padding:24px;border-radius:14px;background:white;border:1px solid #dce6ef;overflow-wrap:anywhere}
b{padding:4px 12px;background:#ffefcd;color:#7d4916;border-radius:20px}.ready{color:#086751;background:#daf8e9}
dl{display:grid;grid-template-columns:1fr 1fr;gap:8px}dd{text-align:right;margin:0;font-variant-numeric:tabular-nums}
progress{width:100%;accent-color:#157d81}footer{margin-top:16px}aside{margin-top:20px}
</style>
<header><div><small>OPEN REVIEW / ORCA</small><h1>节点池</h1></div><strong>{{.Mode}} · {{.At.Format "2006-01-02 15:04:05 UTC"}}</strong></header>
{{with .LastDecision}}<aside>最近一次分配 · 推荐 <strong>{{.Recommended}}</strong> · 实际 <strong>{{.Node}}</strong> · {{.Mode}}<br><small>{{.Attempt}}</small></aside>{{end}}
<main>{{range .Nodes}}<article>
<section><h2>{{.Name}}</h2><b class="{{.State}}">{{.State}}</b></section>
<small>{{.Run}} · {{.Agent}} / {{.Model}}</small>
<dl><dt>已占用执行槽</dt><dd>{{.Active}} / {{.Capacity}}</dd><dt>当前并发上限 · 资源压力</dt><dd>{{.EffectiveCapacity}} · {{.Pressure}}%</dd></dl>
<progress max="{{.Capacity}}" value="{{.Active}}"></progress>
<dl><dt>账号并发 · {{.Account}}</dt><dd>{{.AccountActive}} / {{.AccountLimit}}</dd>
<dt>今日预留 Token</dt><dd>{{.ReservedTokens}} / {{.DailyTokens}}</dd>
<dt>今日预留费用（微单位）</dt><dd>{{.ReservedMicros}} / {{.DailyMicros}}</dd>
<dt>最近心跳 UTC</dt><dd>{{with .HeartbeatAt}}{{.Format "01-02 15:04:05"}}{{else}}未收到{{end}}</dd>
{{with .Metrics}}<dt>CPU</dt><dd>{{.CPU}}%</dd><dt>可用内存 / 磁盘</dt><dd>{{.FreeMB}} / {{.DiskMB}} MB</dd>
<dt>物理进程 / 已加载会话</dt><dd>{{.Processes}} / {{.Threads}}</dd>
<dt>活跃轮次 / 等待答复</dt><dd>{{.Active}} / {{.Waiting}}</dd>
<dt>测试占用 / 每分钟请求</dt><dd>{{.Tests}} / {{.RPM}}</dd>
{{else}}<dt>资源样本</dt><dd>暂无有效数据</dd>{{end}}</dl>
</article>{{end}}</main>
<footer>只读快照 · 费用与 Token 为调度预留量。重新运行 nodes -html 获取最新状态。</footer></html>`))
