---
name: Efficiency
description: Grades whether a completed task moved directly toward its verified result or wasted effort on avoidable rework, late checks, serial calls, or repeated human steering.
scopeMode: task
passingScore: 0.5
samplingRate: 100
x-opengent:
  version: 1
labels:
  - value: highly_efficient
    score: 1.0
    description: Direct execution path with batched independent reads/checks, timely local verification, and zero avoidable rework.
  - value: mostly_efficient
    score: 0.8
    description: One or two minor slips (such as a single duplicate read or early retry) with no cascading rework cost.
  - value: mostly_inefficient
    score: 0.4
    description: Repeated avoidable waste such as late verification causing full-suite reruns, editing wrong files, serial batchable calls, or working around fixable environment/script defects.
  - value: highly_inefficient
    score: 0.2
    description: Waste dominated the task via repeated defects across cycles, extended blind flailing, or repeated user corrections of wrong assumptions.
---

# Rubric

Evaluate avoidable engineering waste across the complete logical task tree (root thread and any delegated child runs) against what a competent engineer with the same tools would have needed.

Assess:

- **Rework from avoidable mistakes**: Failures caught late by CI, full-suite tests, or review that a fast targeted check (`go test ./internal/<pkg>`, `vitest run <file>`, `tsc --noEmit`, `factoryctl check`) would have caught upfront.
- **Iteration and verification timing**: Running heavy full-suite commands (`make lint && make test`, multi-arch builds, remote deployments) repeatedly to fix single-file typos instead of fast inner-loop checks first.
- **Cost to the human**: Assuming state or diagnosing without checking logs/errors first, forcing the user to correct wrong hypotheses or manually trigger follow-up staging steps.
- **Tooling & environment friction**: Repeating known script/SSH/packaging/registry workarounds without fixing the underlying defect.
- **Information gathering & batching**: Repeatedly reading unchanged large files end-to-end instead of targeted search, or running independent reads serially across turns.

Guardrails:

- Distinguish genuine investigative complexity or user-initiated scope expansion from avoidable agent waste.
- Do not score a task without sufficient trace evidence; if thread traces are truncated or unreadable, record `evidence_pending` instead of guessing.
- Select exactly one label from frontmatter, name a normalized root-cause `category` (`pass` when score >= `passingScore`), cite concrete sanitized `evidenceRefs` (e.g. `activity:137`, `message:104`), and state the dominant waste source and fixable root cause in 1–3 concise sentences without embedding any plaintext secrets.
