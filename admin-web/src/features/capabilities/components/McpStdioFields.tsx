import { ChevronDownIcon, ChevronUpIcon, SparklesIcon } from "~/components/icons";
import { useTranslation } from "react-i18next";

import { Field, FieldDescription, FieldError, FieldLabel } from "~/components/ui/field";
import { Input } from "~/components/ui/input";
import { Textarea } from "~/components/ui/textarea";
import {
  type CmdLineError,
  type Install,
  NO_INSTALL,
  type SecretOption,
} from "~/features/capabilities/components/mcpDialogTypes";
import { ValueRows, type ValueRef } from "~/features/capabilities/components/ValueRows";
import { formatCommandLine, splitCommandLine } from "~/features/capabilities/mcpPaste";
import { OptionSelect } from "~/features/config/components/OptionSelect";

export function McpStdioFields({
  tenant,
  projectId,
  serverName,
  editing,
  advancedArgs,
  onAdvancedArgsChange,
  canUseSingleLine,
  cmdLine,
  onCmdLineChange,
  cmdLineError,
  onCmdLineErrorChange,
  command,
  onCommandChange,
  argsText,
  onArgsTextChange,
  effectiveArgs,
  detectedInstall,
  install,
  onInstallChange,
  env,
  onEnvChange,
  secretOptions,
  legacyPlaintextKeys,
}: {
  tenant: string;
  projectId?: string;
  serverName: string;
  editing: boolean;
  advancedArgs: boolean;
  onAdvancedArgsChange: (v: boolean) => void;
  canUseSingleLine: boolean;
  cmdLine: string;
  onCmdLineChange: (v: string) => void;
  cmdLineError: CmdLineError;
  onCmdLineErrorChange: (v: CmdLineError) => void;
  command: string;
  onCommandChange: (v: string) => void;
  argsText: string;
  onArgsTextChange: (v: string) => void;
  effectiveArgs: string[];
  detectedInstall: Install | null;
  install: Install | null;
  onInstallChange: (v: Install | null) => void;
  env: ValueRef[];
  onEnvChange: (v: ValueRef[]) => void;
  secretOptions: SecretOption[];
  legacyPlaintextKeys?: ReadonlySet<string>;
}) {
  const { t } = useTranslation(["capabilities"]);

  return (
    <>
      {!advancedArgs ? (
        <Field data-invalid={Boolean(cmdLineError)}>
          <div className="flex items-center justify-between gap-2">
            <FieldLabel htmlFor="mcp-command">{t("capabilities:mcp.command")}</FieldLabel>
            <button
              type="button"
              className="inline-flex items-center gap-1 text-xs text-muted-foreground hover:text-foreground"
              onClick={() => {
                onCmdLineErrorChange(null);
                onAdvancedArgsChange(true);
              }}
            >
              <ChevronDownIcon className="size-3.5" />
              {t("capabilities:mcp.expandArgs")}
            </button>
          </div>
          <Input
            id="mcp-command"
            className="font-mono"
            placeholder="npx -y @acme/mcp@1.2.3"
            value={cmdLine}
            onChange={(e) => {
              const next = e.target.value;
              onCmdLineChange(next);
              const split = splitCommandLine(next);
              if (split.ok) {
                onCmdLineErrorChange(null);
                onCommandChange(split.command);
                onArgsTextChange(split.args.join("\n"));
              } else {
                onCmdLineErrorChange(split.reason);
              }
            }}
          />
          <FieldDescription>{t("capabilities:mcp.commandLineHelp")}</FieldDescription>
          {cmdLineError ? (
            <FieldError>{t(`capabilities:mcp.commandLineErrors.${cmdLineError}`)}</FieldError>
          ) : null}
        </Field>
      ) : (
        <>
          <Field>
            <div className="flex items-center justify-between gap-2">
              <FieldLabel htmlFor="mcp-command">{t("capabilities:mcp.command")}</FieldLabel>
              {canUseSingleLine ? (
                <button
                  type="button"
                  className="inline-flex items-center gap-1 text-xs text-muted-foreground hover:text-foreground"
                  onClick={() => {
                    onCmdLineChange(formatCommandLine(command, effectiveArgs));
                    onCmdLineErrorChange(null);
                    onAdvancedArgsChange(false);
                  }}
                >
                  <ChevronUpIcon className="size-3.5" />
                  {t("capabilities:mcp.collapseArgs")}
                </button>
              ) : null}
            </div>
            <Input
              id="mcp-command"
              className="font-mono"
              placeholder="npx"
              value={command}
              onChange={(e) => onCommandChange(e.target.value)}
              onPaste={(e) => {
                if (editing || argsText.trim() !== "") return;
                const pasted = e.clipboardData?.getData("text/plain") ?? "";
                if (!/\s/.test(pasted.trim()) || pasted.includes("{")) return;
                const split = splitCommandLine(pasted);
                if (split.ok && split.args.length > 0) {
                  e.preventDefault();
                  onCommandChange(split.command);
                  onArgsTextChange(split.args.join("\n"));
                }
              }}
            />
          </Field>
          <Field>
            <FieldLabel htmlFor="mcp-args">{t("capabilities:mcp.args")}</FieldLabel>
            <Textarea
              id="mcp-args"
              rows={3}
              className="font-mono"
              placeholder={"-y\n@acme/mcp@1.2.3"}
              value={argsText}
              onChange={(e) => onArgsTextChange(e.target.value)}
            />
            <FieldDescription>{t("capabilities:mcp.argsHelp")}</FieldDescription>
          </Field>
        </>
      )}
      {detectedInstall ? (
        <button
          type="button"
          className="inline-flex w-fit items-center gap-1.5 rounded-md border bg-muted/40 px-2.5 py-1 text-xs text-foreground hover:bg-muted"
          onClick={() => onInstallChange(detectedInstall)}
        >
          <SparklesIcon className="size-3.5 text-primary" />
          {t("capabilities:mcp.detectedInstallHint", {
            type: detectedInstall.type === "npm" ? "npm" : "PyPI",
            pkg: detectedInstall.package,
            version: detectedInstall.version,
          })}
        </button>
      ) : null}
      <Field>
        <FieldLabel>{t("capabilities:mcp.install")}</FieldLabel>
        <div className="flex flex-wrap gap-2">
          <OptionSelect
            className="w-auto min-w-28"
            label={t("capabilities:mcp.installType")}
            value={install?.type ?? NO_INSTALL}
            options={[
              { value: NO_INSTALL, label: t("capabilities:mcp.noInstall") },
              { value: "npm", label: "npm" },
              { value: "pypi", label: "PyPI" },
            ]}
            onChange={(v) =>
              onInstallChange(
                v === NO_INSTALL
                  ? null
                  : {
                      type: v as Install["type"],
                      package: install?.package ?? "",
                      version: install?.version ?? "",
                    },
              )
            }
          />
          {install ? (
            <>
              <Input
                aria-label={t("capabilities:mcp.package")}
                className="w-56 font-mono"
                placeholder="@acme/mcp"
                value={install.package}
                onChange={(e) => onInstallChange({ ...install, package: e.target.value })}
              />
              <Input
                aria-label={t("capabilities:mcp.version")}
                className="w-28 font-mono"
                placeholder="1.2.3"
                value={install.version}
                onChange={(e) => onInstallChange({ ...install, version: e.target.value })}
              />
            </>
          ) : null}
        </div>
        <FieldDescription>{t("capabilities:mcp.installHelp")}</FieldDescription>
      </Field>
      <Field>
        <FieldLabel>{t("capabilities:mcp.env")}</FieldLabel>
        <ValueRows
          label={t("capabilities:mcp.env")}
          rows={env}
          onChange={onEnvChange}
          secrets={secretOptions}
          namePlaceholder="API_TOKEN"
          tenant={tenant}
          projectId={projectId}
          serverName={serverName}
          fieldKind="env"
          legacyPlaintextKeys={legacyPlaintextKeys}
        />
      </Field>
    </>
  );
}
