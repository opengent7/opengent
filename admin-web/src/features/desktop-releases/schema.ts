import { z } from "zod";

import { i18n } from "~/i18n";

export const DESKTOP_SEMVER_RE =
  /^(?:0|[1-9]\d*)\.(?:0|[1-9]\d*)\.(?:0|[1-9]\d*)(?:-(?:0|[1-9]\d*|\d*[A-Za-z-][0-9A-Za-z-]*)(?:\.(?:0|[1-9]\d*|\d*[A-Za-z-][0-9A-Za-z-]*))*)?(?:\+[0-9A-Za-z-]+(?:\.[0-9A-Za-z-]+)*)?$/;

type ParsedSemver = {
  major: number;
  minor: number;
  patch: number;
  prerelease: string[];
};

function parseSemver(raw: string): ParsedSemver | null {
  if (!DESKTOP_SEMVER_RE.test(raw)) return null;
  const noBuild = raw.split("+")[0]!;
  const dash = noBuild.indexOf("-");
  const core = dash === -1 ? noBuild : noBuild.slice(0, dash);
  const pre = dash === -1 ? [] : noBuild.slice(dash + 1).split(".");
  if (pre.some((p) => p === "")) return null;
  const [major, minor, patch] = core.split(".").map(Number);
  return { major: major!, minor: minor!, patch: patch!, prerelease: pre };
}

export function compareSemver(a: string, b: string): number {
  const pa = parseSemver(a);
  const pb = parseSemver(b);
  if (!pa || !pb) return 0;
  if (pa.major !== pb.major) return pa.major - pb.major;
  if (pa.minor !== pb.minor) return pa.minor - pb.minor;
  if (pa.patch !== pb.patch) return pa.patch - pb.patch;
  if (pa.prerelease.length === 0 && pb.prerelease.length === 0) return 0;
  if (pa.prerelease.length === 0) return 1;
  if (pb.prerelease.length === 0) return -1;
  const len = Math.max(pa.prerelease.length, pb.prerelease.length);
  for (let i = 0; i < len; i++) {
    const ia = pa.prerelease[i];
    const ib = pb.prerelease[i];
    if (ia === undefined) return -1;
    if (ib === undefined) return 1;
    const na = /^\d+$/.test(ia);
    const nb = /^\d+$/.test(ib);
    if (na && nb) {
      const diff = Number(ia) - Number(ib);
      if (diff !== 0) return diff;
    } else if (na !== nb) {
      return na ? -1 : 1;
    } else if (ia !== ib) {
      return ia < ib ? -1 : 1;
    }
  }
  return 0;
}

export const desktopPolicySchema = z
  .object({
    recommended_version: z.string().trim(),
    minimum_version: z.string().trim(),
  })
  .superRefine((v, ctx) => {
    const recValid = v.recommended_version === "" || parseSemver(v.recommended_version) !== null;
    const minValid = v.minimum_version === "" || parseSemver(v.minimum_version) !== null;
    if (!recValid) {
      ctx.addIssue({
        code: "custom",
        path: ["recommended_version"],
        message: i18n.t("platform:desktop.validation.version"),
      });
    }
    if (!minValid) {
      ctx.addIssue({
        code: "custom",
        path: ["minimum_version"],
        message: i18n.t("platform:desktop.validation.version"),
      });
    }
    if (
      recValid &&
      minValid &&
      v.recommended_version !== "" &&
      v.minimum_version !== "" &&
      compareSemver(v.minimum_version, v.recommended_version) > 0
    ) {
      ctx.addIssue({
        code: "custom",
        path: ["minimum_version"],
        message: i18n.t("platform:desktop.validation.policyMinExceedsRec"),
      });
    }
  });
