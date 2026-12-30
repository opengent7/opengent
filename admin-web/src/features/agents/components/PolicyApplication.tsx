import type { components } from "@opengent/sdk";
import { useTranslation } from "react-i18next";

import { Badge } from "~/components/ui/badge";
import { useRowWindow } from "~/hooks/useRowWindow";

type Limitation = components["schemas"]["T3McpLimitation"];

const reasons = [
  "name_unsupported",
  "policy_disabled",
  "agent_unavailable",
  "agent_unsupported",
  "tool_filter_unsupported",
  "transport_unsupported",
  "gateway_unsupported",
  "runtime_upgrade_required",
] as const;

function indexLimitations(items?: Limitation[]) {
  const result = new Map<string, Limitation>();
  for (const item of items ?? []) {
    result.set(JSON.stringify([item.name, item.driver, item.reason]), item);
  }
  return result;
}

export function McpLimitations({
  actual,
  desired,
}: {
  actual?: Limitation[];
  desired?: Limitation[];
}) {
  const reported = indexLimitations(actual);
  const expected = indexLimitations(desired);
  const same =
    reported.size === expected.size && [...reported.keys()].every((key) => expected.has(key));
  return (
    <>
      <LimitationList items={reported} source={same ? "both" : "actual"} />
      {!same && <LimitationList items={expected} source="desired" />}
    </>
  );
}

function LimitationList({
  items,
  source,
}: {
  items: Map<string, Limitation>;
  source: "actual" | "desired" | "both";
}) {
  const { t } = useTranslation("agents");
  const entries = [...items];
  const {
    range: rows,
    ref: scroller,
    enabled,
  } = useRowWindow<HTMLDivElement>(entries.length, 68, 340, 50);
  if (!entries.length) return null;
  const title = t(`t3Policy.preview.mcp.${source}`);
  const visible = entries.slice(rows.startIndex, rows.endIndex);
  return (
    <div className="flex min-w-0 flex-col gap-1 text-xs break-words">
      <span className="font-medium">{title}</span>
      <div ref={scroller} style={enabled ? { maxHeight: 340, overflowY: "auto" } : undefined}>
        <ul
          aria-label={title}
          className="flex flex-col gap-2"
          style={
            enabled ? { paddingTop: rows.topSpacer, paddingBottom: rows.bottomSpacer } : undefined
          }
        >
          {visible.map(([key, { name, driver, reason }]) => {
            const code = reasons.find((item) => item === reason) ?? "unknown";
            return (
              <li key={key} className="flex flex-col gap-1 rounded-md border p-2">
                <div className="flex flex-wrap items-center gap-2">
                  <span className="font-medium break-all">{name}</span>
                  <Badge variant="outline">
                    {driver
                      ? t("t3Policy.preview.mcp.driver", { driver })
                      : t("t3Policy.preview.mcp.all")}
                  </Badge>
                </div>
                <p>
                  {t(`t3Policy.preview.mcp.${code}`)} <code>{code}</code>
                </p>
              </li>
            );
          })}
        </ul>
      </div>
    </div>
  );
}

export function PolicyApplication({
  receipt,
  desired,
}: {
  receipt?: components["schemas"]["T3PolicyApplication"];
  desired?: Limitation[];
}) {
  const { t } = useTranslation("agents");
  const state = receipt?.state;
  const status = receipt?.failures?.length
    ? "failed"
    : state === "loaded" || state === "pending" || state === "failed"
      ? state
      : "unknown";

  return (
    <div role="status" className="flex min-w-0 flex-col items-start gap-1 text-xs break-all">
      <Badge
        data-testid="t3-policy-application-state"
        variant={status === "failed" ? "destructive" : "outline"}
      >
        {t(`t3Policy.preview.states.${status}`)}
      </Badge>
      <McpLimitations actual={receipt?.mcp_limitations} desired={desired} />
      {receipt?.failures?.length ? (
        <span>
          {t("t3Policy.preview.applicationFailures")} {receipt.failures.join(", ")}
        </span>
      ) : null}
      {status === "failed" && receipt?.retryable ? (
        <span>{t("t3Policy.preview.applicationRetryable")}</span>
      ) : null}
      {receipt?.config_seq !== undefined ? (
        <span>
          {t("t3Policy.preview.sequence", {
            seq: receipt.config_seq,
            revision: receipt.capability_revision ?? "—",
          })}
        </span>
      ) : null}
      {receipt?.normalized_digest ? (
        <span className="font-mono">
          {t("t3Policy.preview.normalized")} {receipt.normalized_digest}
        </span>
      ) : null}
    </div>
  );
}
