# Open Review recovery runbooks

- [交付与接入 · P23–P30](orca-delivery-center.md)

[Bot 连接、私有 GitLab 和个人 Orca 接入](bot-connections.md)


These documents are versioned operator guidance for the alerts in
`deploy/observability/open-review-alerts.yml`. They do not authorize the tenant
Console to execute shell commands, purge queues, rotate credentials, or mutate
provider state. Every recovery action must retain its incident, actor, exact
target, start/end time, verification evidence, and rollback decision.

- [Review backlog recovery](review-backlog-recovery.md)
- [Broker rebuild from outbox](broker-rebuild-from-outbox.md)
- [Provider publication recovery](provider-publication-recovery.md)
