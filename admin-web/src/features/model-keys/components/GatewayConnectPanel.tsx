import { CheckIcon, ChevronDownIcon, ChevronRightIcon, CopyIcon, TerminalIcon } from "lucide-react";
import { useState } from "react";
import { useTranslation } from "react-i18next";

import { Button } from "~/components/ui/button";
import { Card, CardContent, CardDescription, CardHeader, CardTitle } from "~/components/ui/card";
import { Tabs, TabsContent, TabsList, TabsTrigger } from "~/components/ui/tabs";
import type { ModelGatewayEndpoints } from "~/features/model-keys/api";

type GatewayConnectPanelProps = {
  endpoints?: ModelGatewayEndpoints;
  defaultOpen?: boolean;
};

function CopyButton({ value, label }: { value: string; label: string }) {
  const { t } = useTranslation("common");
  const [copied, setCopied] = useState(false);
  return (
    <Button
      type="button"
      variant="ghost"
      size="sm"
      className="h-7 px-2 text-xs"
      aria-label={`${t(copied ? "actions.copied" : "actions.copy")} ${label}`}
      onClick={async () => {
        try {
          await navigator.clipboard.writeText(value);
          setCopied(true);
          window.setTimeout(() => setCopied(false), 1800);
        } catch {
          // 剪贴板不可用时静默忽略
        }
      }}
    >
      {copied ? <CheckIcon data-icon="inline-start" /> : <CopyIcon data-icon="inline-start" />}
      {t(copied ? "actions.copied" : "actions.copy")}
    </Button>
  );
}

export function GatewayConnectPanel({ endpoints, defaultOpen = true }: GatewayConnectPanelProps) {
  const { t } = useTranslation("modelKeys");
  const [open, setOpen] = useState(defaultOpen);
  if (!endpoints) return null;

  const snippets = {
    claudeCode: `export ANTHROPIC_BASE_URL="${endpoints.anthropic}"\nexport ANTHROPIC_AUTH_TOKEN="<YOUR_OGVK_KEY>"\nexport ANTHROPIC_MODEL="<MODEL_SLUG>"\nclaude`,
    codex: `export OPENAI_BASE_URL="${endpoints.responses}"\nexport OPENAI_API_KEY="<YOUR_OGVK_KEY>"\ncodex -c model="<MODEL_SLUG>" -c wire_api="responses"`,
    curl: `curl "${endpoints.chat}/chat/completions" \\\n  -H "Authorization: Bearer <YOUR_OGVK_KEY>" \\\n  -H "Content-Type: application/json" \\\n  -d '{"model":"<MODEL_SLUG>","messages":[{"role":"user","content":"Hello"}]}'`,
    python: `from openai import OpenAI\n\nclient = OpenAI(\n    base_url="${endpoints.chat}",\n    api_key="<YOUR_OGVK_KEY>",\n)\nresp = client.chat.completions.create(\n    model="<MODEL_SLUG>",\n    messages=[{"role": "user", "content": "Hello"}],\n)`,
  };

  return (
    <Card data-testid="gateway-connect-panel">
      <CardHeader className="flex flex-row items-center justify-between gap-3 py-3.5">
        <button
          type="button"
          className="flex min-w-0 flex-1 items-center gap-2 text-left"
          onClick={() => setOpen((v) => !v)}
        >
          <TerminalIcon className="size-4 shrink-0 text-muted-foreground" />
          <div className="min-w-0">
            <CardTitle className="text-sm">{t("connect.title")}</CardTitle>
            <CardDescription className="text-xs">{t("connect.description")}</CardDescription>
          </div>
        </button>
        <Button
          type="button"
          variant="ghost"
          size="icon-sm"
          aria-expanded={open}
          onClick={() => setOpen((v) => !v)}
        >
          {open ? <ChevronDownIcon className="size-4" /> : <ChevronRightIcon className="size-4" />}
        </Button>
      </CardHeader>

      {open ? (
        <CardContent className="flex flex-col gap-4 border-t pt-4">
          <div className="grid gap-2.5 md:grid-cols-3">
            {(
              [
                ["anthropic", t("endpoints.anthropic"), endpoints.anthropic],
                ["responses", t("endpoints.responses"), endpoints.responses],
                ["chat", t("endpoints.chat"), endpoints.chat],
              ] as const
            ).map(([key, label, url]) => (
              <div
                key={key}
                className="flex flex-col gap-1 rounded-lg border bg-muted/20 px-3 py-2"
              >
                <div className="flex items-center justify-between gap-2">
                  <span className="text-xs font-medium text-muted-foreground">{label}</span>
                  <CopyButton value={url} label={label} />
                </div>
                <code className="truncate font-mono text-xs text-foreground" title={url}>
                  {url}
                </code>
              </div>
            ))}
          </div>

          <Tabs defaultValue="claudeCode">
            <TabsList variant="line">
              <TabsTrigger value="claudeCode">{t("connect.tabs.claudeCode")}</TabsTrigger>
              <TabsTrigger value="codex">{t("connect.tabs.codex")}</TabsTrigger>
              <TabsTrigger value="curl">{t("connect.tabs.curl")}</TabsTrigger>
              <TabsTrigger value="python">{t("connect.tabs.python")}</TabsTrigger>
            </TabsList>
            {(
              [
                ["claudeCode", t("connect.tabs.claudeCode"), snippets.claudeCode],
                ["codex", t("connect.tabs.codex"), snippets.codex],
                ["curl", t("connect.tabs.curl"), snippets.curl],
                ["python", t("connect.tabs.python"), snippets.python],
              ] as const
            ).map(([key, label, code]) => (
              <TabsContent key={key} value={key} className="pt-2">
                <div className="relative rounded-lg border bg-muted/30 p-3">
                  <div className="absolute top-2 right-2">
                    <CopyButton value={code} label={label} />
                  </div>
                  <pre className="overflow-x-auto pr-20 font-mono text-xs leading-relaxed text-foreground">
                    <code>{code}</code>
                  </pre>
                </div>
              </TabsContent>
            ))}
          </Tabs>
        </CardContent>
      ) : null}
    </Card>
  );
}
