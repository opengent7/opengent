import { TriangleAlertIcon } from "lucide-react";
import { useTranslation } from "react-i18next";

import { HelpTip } from "~/components/HelpTip";
import { Alert, AlertDescription, AlertTitle } from "~/components/ui/alert";
import { Field, FieldLabel } from "~/components/ui/field";
import { Switch } from "~/components/ui/switch";

/**
 * 能开启"后端只有一个上游账户"确认的插件（第 195 项）：New API 与 Sub2API 把 previous_response_id 原样转给上游；CLIProxyAPI
 * 把 Responses 转成 Chat，不能继续。与服务端 domain.SingleUpstreamAccountPlugin 一致。
 */
export const SINGLE_ACCOUNT_PLUGINS: readonly string[] = ["new-api", "sub2api"];

type SingleUpstreamAccountFieldProps = {
  checked: boolean;
  onChange: (v: boolean) => void;
};

/**
 * 外部连接的"这个连接的模型在后端只有一个上游账户"（第 195 项，默认关）：开启后 Responses 的回复与自有连接一样登记 continuation
 * 绑定。后端实际上有多个上游账户时成员会看到上游的"previous response not found"一类错误，开启时显示警告。
 */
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
