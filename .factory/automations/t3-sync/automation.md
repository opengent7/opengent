---
displayName: 每日同步上游 T3 Code 并更新子模块
enabled: true
stage: sync
triggers:
  - provider: schedule
    event: cron_fired
    schedule:
      name: daily
      cron: "30 19 * * *"
x-opengent:
  scheduledTaskId: scheduled-task:75a1f706-cdb2-4743-bebf-d5054baf50e4
---

Execute the authorized daily upstream `pingdotgg/t3code` synchronization workflow for `opengent`.

Follow `.factory/stages/sync.md`, the registered runbook `docs/runtime/dev-t3code-sync.md`, and `.factory/stages/deliver.md` to verify baselines, audit cross-repo boundaries, publish dual-arch `t3code:<rev>` artifacts before opening the main-repo gitlink PR, and enforce all local CI-equivalent gates.
