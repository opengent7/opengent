---
displayName: 每日 Agent 效能评分与自我进化巡检
enabled: true
stage: measure
triggers:
  - provider: schedule
    event: cron_fired
    schedule:
      name: daily
      cron: "30 20 * * *"
x-opengent:
  scheduledTaskId: scheduled-task:b474e089-2766-4544-8cde-aa107c24ead7
  selfExcludeMarkers:
    - "[Self-Improvement]"
    - "自我进化巡检"
    - "self-improvement Automation"
---

Execute the daily incremental measurement, v2 ledger reconciliation, and gated self-improvement cycle for the `opengent` project.

Follow `.factory/stages/measure.md` strictly, using `factoryctl` for all deterministic scoring math, deduplication, PR lifecycle tracking, non-overlapping window reporting, and anti-overfitting threshold gating. Only advance into `.factory/stages/triage.md` when the deterministic gate triggers for an uncovered, in-scope root cause.
