import type { components } from "@opengent/sdk";
import { CheckIcon, CircleAlertIcon, TriangleAlertIcon } from "~/components/icons";
import { useTranslation } from "react-i18next";

import { Alert, AlertDescription, AlertTitle } from "~/components/ui/alert";
import { Button } from "~/components/ui/button";
import { strictCheckReason } from "~/features/machines/sandboxCapabilities";

type Check = components["schemas"]["SandboxCheck"];

const checkReasons = [
  "daytona_network_tier",
  "daytona_api_key_permissions",
  "daytona_organization_suspended",
  "daytona_region",
  "vercel_plan_hobby",
  "vercel_project_not_found",
] as const;

function checkReason(error: string | undefined): (typeof checkReasons)[number] | null {
  if (!error) return null;
  return checkReasons.find((r) => error.startsWith(`${r}:`)) ?? null;
}

type SandboxCheckResultProps = {
  check: Check;
  selfHostedTrafficNote?: boolean;
  onSwitchToRelay?: () => void;
};

export function SandboxCheckResult({
  check,
  selfHostedTrafficNote = false,
  onSwitchToRelay,
}: SandboxCheckResultProps) {
  const { t } = useTranslation("machines");
  if (check.ok) {
    return (
      <>
        <Alert>
          <CheckIcon />
          <AlertTitle>
            {t(selfHostedTrafficNote ? "sandbox.checkApiOk" : "sandbox.checkOk")}
          </AlertTitle>
          {selfHostedTrafficNote ? (
            <AlertDescription>{t("sandbox.checkTrafficDeferred")}</AlertDescription>
          ) : null}
        </Alert>
        {check.warnings?.map((w) => (
          <Alert key={w} className="*:[svg]:text-warning">
            <TriangleAlertIcon />
            <AlertTitle>{t(`sandbox.checkWarnings.${w}.title`)}</AlertTitle>
            <AlertDescription className="flex flex-col items-start gap-2">
              <p>{t(`sandbox.checkWarnings.${w}.description`)}</p>
              {w === "platform_entry_private" && onSwitchToRelay ? (
                <Button variant="outline" size="sm" onClick={onSwitchToRelay}>
                  {t("sandbox.switchToRelay")}
                </Button>
              ) : null}
            </AlertDescription>
          </Alert>
        ))}
      </>
    );
  }
  const reason = checkReason(check.error);
  const strict = strictCheckReason(check.error);
  return (
    <Alert variant="destructive">
      <CircleAlertIcon />
      <AlertTitle>
        {reason
          ? t(`sandbox.checkReasons.${reason}`)
          : strict
            ? t(`targetSettings.strictReasons.${strict}`)
            : check.reachable
              ? t("sandbox.checkUnauthorized")
              : t("sandbox.checkUnreachable")}
      </AlertTitle>
      {check.error ? (
        <AlertDescription>
          <p className="break-all">{check.error}</p>
        </AlertDescription>
      ) : null}
    </Alert>
  );
}
