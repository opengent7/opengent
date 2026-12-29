import path from "node:path";
import { fileURLToPath } from "node:url";

import { checkAuditLabels } from "./audit-labels-contract.mjs";

export {
  checkAuditLabels,
  collectGoAuditLiterals,
  collectGoAuditLiteralsFromSource,
  DYNAMIC_SYSTEM_ACTIONS,
  parseOpenApiWriteOps,
  TAG_TO_AUDIT_RESOURCE_TYPE,
  tagToAuditResourceType,
} from "./audit-labels-contract.mjs";

const defaultRepoRoot = path.resolve(path.dirname(fileURLToPath(import.meta.url)), "../..");

if (process.argv[1] && path.resolve(process.argv[1]) === fileURLToPath(import.meta.url)) {
  try {
    const rootArgIdx = process.argv.indexOf("--root");
    let root = defaultRepoRoot;
    if (rootArgIdx >= 0) {
      if (!process.argv[rootArgIdx + 1]) {
        throw new Error("--root requires a directory path");
      }
      root = path.resolve(process.argv[rootArgIdx + 1]);
    }
    const res = checkAuditLabels(root);
    if (!res.ok) {
      console.error(
        `audit label parity check failed (${res.problems.length} issue(s)):\n  ${res.problems.join("\n  ")}`,
      );
      process.exit(1);
    }
    console.log(
      `audit labels consistent (openapi=${res.counts.openApiWriteOps}, dynamic=${res.counts.dynamicActions}, tags=${res.counts.openApiTags}, goActions=${res.counts.goActions}, goTypes=${res.counts.goResourceTypes})`,
    );
  } catch (err) {
    console.error(`audit label parity check failed: ${err?.message || String(err)}`);
    process.exit(1);
  }
}
