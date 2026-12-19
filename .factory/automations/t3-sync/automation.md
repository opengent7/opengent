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

Follow `.factory/stages/sync.md`, the registered runbook `docs/runtime/dev-t3code-sync.md`, `.factory/stages/review.md`, `.factory/stages/deliver.md`, and `.factory/stages/handoff.md` to verify baselines, audit cross-repo boundaries, run dual-model (`Claude Opus 5.5` + `Codex gpt-6.3-astra`, `medium`, `reviewMode: "dual"`) independent blind review on Leg 1, enforce the PRD §11.6 real-instance gate (holding as Draft PR with a full merge-result boundary-impact summary whenever live verification cannot run unattended), publish dual-arch `t3code:<rev>` artifacts from exact `MERGED_FULL_SHA` before opening the main-repo gitlink PR, enforce all local CI-equivalent gates, and non-destructively fast-forward local `main` when zero dirty/untracked overlap exists.
