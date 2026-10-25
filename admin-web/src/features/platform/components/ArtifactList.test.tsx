import type { components } from "@opengent/sdk";
import { render, screen } from "@testing-library/react";
import { expect, it } from "vite-plus/test";

import { artifactsInProgress } from "~/features/platform/api";
import { ArtifactList } from "~/features/platform/components/ArtifactList";

type Artifact = components["schemas"]["AgentArtifact"];
type Version = components["schemas"]["AgentVersion"];

const READY: Artifact = {
  platform: "linux-x64",
  status: "ready",
  source: "fetch",
  sha256: "c4458a336126e9cbcb0afd3c647d0f1d5a658d1c77312967fa9b1cc0ca0c84f2",
  size_bytes: 122_431_346,
  error: "",
  updated_at: "2026-10-25T08:00:00Z",
};
const FAILED: Artifact = {
  platform: "linux-arm64",
  status: "failed",
  source: "fetch",
  sha256: "",
  size_bytes: 0,
  error: "npm registry: HTTP 404",
  updated_at: "2026-10-25T08:00:00Z",
};

it("shows each platform with its status, size and failure reason", () => {
  render(<ArtifactList artifacts={[READY, FAILED]} />);
  expect(screen.getByText("linux-x64")).toBeTruthy();
  expect(screen.getByText("可用")).toBeTruthy();
  expect(screen.getByText(/c4458a336126/)).toBeTruthy();
  expect(screen.getByText("失败")).toBeTruthy();
  expect(screen.getByText("npm registry: HTTP 404")).toBeTruthy();
});

it("shows a placeholder without artifacts", () => {
  render(<ArtifactList artifacts={undefined} />);
  expect(screen.getByText("未拉取")).toBeTruthy();
});

it("polls only while an artifact is queued or fetching", () => {
  const version = (artifacts: Artifact[]) => ({ artifacts }) as unknown as Version;
  expect(artifactsInProgress([version([READY, FAILED])])).toBe(false);
  expect(artifactsInProgress([version([{ ...FAILED, status: "pending" }])])).toBe(true);
  expect(artifactsInProgress([version([{ ...READY, status: "fetching" }])])).toBe(true);
  expect(artifactsInProgress(undefined)).toBe(false);
});
