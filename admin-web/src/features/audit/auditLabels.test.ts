import { readFileSync } from "node:fs";
import path from "node:path";
import { describe, expect, it } from "vite-plus/test";

import enAudit from "~/i18n/locales/en-US/audit.json";
import zhAudit from "~/i18n/locales/zh-CN/audit.json";

// oxlint-disable-next-line eslint/no-restricted-imports -- shared pure-Node audit label contract in admin-web/scripts
import {
  collectGoAuditLiterals,
  DYNAMIC_SYSTEM_ACTIONS,
  parseOpenApiWriteOps,
  tagToAuditResourceType,
} from "../../../scripts/audit-labels-contract.mjs";

const SPEC_PATH = path.resolve(import.meta.dirname, "../../../../server/api/openapi.yaml");
const SERVER_INTERNAL_DIR = path.resolve(import.meta.dirname, "../../../../server/internal");

describe("audit i18n label completeness", () => {
  const { opIds, tags } = parseOpenApiWriteOps(readFileSync(SPEC_PATH, "utf8"));

  it("defines labels for every OpenAPI write operationId in zh-CN and en-US", () => {
    expect(opIds.length).toBeGreaterThan(200);
    const zhActions = zhAudit.actions as Record<string, string>;
    const enActions = enAudit.actions as Record<string, string>;
    const missingZh = opIds.filter((id) => !zhActions[id]);
    const missingEn = opIds.filter((id) => !enActions[id]);
    expect(missingZh).toEqual([]);
    expect(missingEn).toEqual([]);
  });

  it("defines labels for dynamic backend/system audit actions in zh-CN and en-US", () => {
    const zhActions = zhAudit.actions as Record<string, string>;
    const enActions = enAudit.actions as Record<string, string>;
    const missingZh = DYNAMIC_SYSTEM_ACTIONS.filter((id) => !zhActions[id]);
    const missingEn = DYNAMIC_SYSTEM_ACTIONS.filter((id) => !enActions[id]);
    expect(missingZh).toEqual([]);
    expect(missingEn).toEqual([]);
  });

  it("defines labels for every OpenAPI tag-derived audit resource type in zh-CN and en-US", () => {
    const zhTypes = zhAudit.resourceTypes as Record<string, string>;
    const enTypes = enAudit.resourceTypes as Record<string, string>;
    const resourceTypes = [...tags].map(tagToAuditResourceType);
    const missingZh = resourceTypes.filter((rt) => !zhTypes[rt]);
    const missingEn = resourceTypes.filter((rt) => !enTypes[rt]);
    expect(missingZh).toEqual([]);
    expect(missingEn).toEqual([]);
  });

  it("defines labels for every literal audit.Entry Action and ResourceType in server/internal", () => {
    const { actions, resourceTypes } = collectGoAuditLiterals(SERVER_INTERNAL_DIR);
    expect(actions.size).toBeGreaterThan(50);
    expect(resourceTypes.size).toBeGreaterThan(20);
    const zhActions = zhAudit.actions as Record<string, string>;
    const enActions = enAudit.actions as Record<string, string>;
    const zhTypes = zhAudit.resourceTypes as Record<string, string>;
    const enTypes = enAudit.resourceTypes as Record<string, string>;
    expect([...actions].filter((id) => !zhActions[id])).toEqual([]);
    expect([...actions].filter((id) => !enActions[id])).toEqual([]);
    expect([...resourceTypes].filter((rt) => !zhTypes[rt])).toEqual([]);
    expect([...resourceTypes].filter((rt) => !enTypes[rt])).toEqual([]);
  });
});
