import { TriangleAlertIcon } from "~/components/icons";
import { useTranslation } from "react-i18next";

import { HelpTip } from "~/components/HelpTip";
import { Alert, AlertDescription, AlertTitle } from "~/components/ui/alert";
import { Field, FieldLabel } from "~/components/ui/field";
import { Switch } from "~/components/ui/switch";

export const SINGLE_ACCOUNT_PLUGINS: readonly string[] = ["new-api", "sub2api"];

type SingleUpstreamAccountFieldProps = {
  checked: boolean;
  onChange: (v: boolean) => void;
};

export function SingleUpstreamAccountField({ checked, onChange }: SingleUpstreamAccountFieldProps) {
  const { t } = useTranslation("gatewaySwitches");
  return (
    <>
      <Field orientation="horizontal">
        <Switch id="mgw-single-account" checked={checked} onCheckedChange={onChange} />
        <div className="flex items-center gap-1.5">
          <FieldLabel htmlFor="mgw-single-account">{t("connection.singleAccount")}</FieldLabel>
          <HelpTip content={t("connection.singleAccountHelp")} />
        </div>
      </Field>
      {checked ? (
        <Alert variant="destructive" data-testid="single-account-warning">
          <TriangleAlertIcon />
          <AlertTitle>{t("connection.singleAccountWarningTitle")}</AlertTitle>
          <AlertDescription>{t("connection.singleAccountWarning")}</AlertDescription>
        </Alert>
      ) : null}
    </>
  );
}
