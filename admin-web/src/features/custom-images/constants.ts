import type { components } from "@opengent/sdk";

type CustomImage = components["schemas"]["CustomImage"];
type Vulnerability = components["schemas"]["CustomImageVulnerability"];

export const IMAGE_SCOPES = [
  "tenant",
  "project",
] as const satisfies readonly CustomImage["scope"][];

export const IMAGE_STATUSES = [
  "active",
  "deprecated",
] as const satisfies readonly CustomImage["status"][];

export const SEVERITIES = [
  "CRITICAL",
  "HIGH",
  "MEDIUM",
  "LOW",
  "UNKNOWN",
] as const satisfies readonly Vulnerability["severity"][];
export type Severity = (typeof SEVERITIES)[number];

export const FINDING_SORTS = ["severity", "package", "id"] as const;
export type FindingSort = (typeof FINDING_SORTS)[number];
