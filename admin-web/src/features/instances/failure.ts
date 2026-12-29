import { i18n } from "~/i18n";

export type InstanceFailure = {
  reason: string;
  action?: string;
  detail?: string;
};

function lookup(group: "statusReasons" | "failureActions" | "warningReasons", code: string) {
  const key = `instances:${group}.${code}`;
  return code && i18n.exists(key) ? String(i18n.t(key as never)) : undefined;
}

function rawDetail(code: string, message: string): string {
  if (!message) return code;
  return !code || message.startsWith(`${code}:`) ? message : `${code}: ${message}`;
}

export function describeFailure(code: string, message = ""): InstanceFailure {
  const reason = lookup("statusReasons", code);
  const detail = rawDetail(code, message);
  if (!reason) return { reason: detail };
  return { reason, action: lookup("failureActions", code), detail };
}

export function describeWarning(code: string, message = ""): InstanceFailure {
  const reason = lookup("warningReasons", code);
  const detail = rawDetail(code, message);
  return reason ? { reason, detail } : { reason: detail };
}

export function failureText({ reason, action, detail }: InstanceFailure): string {
  const summary = action ? i18n.t("instances:failureSummary", { reason, action }) : reason;
  return detail ? i18n.t("instances:failureWithDetail", { summary, detail }) : summary;
}
