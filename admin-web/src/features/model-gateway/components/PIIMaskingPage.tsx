import type { components } from "@opengent/sdk";
import { useQuery } from "@tanstack/react-query";
import { PlayIcon, PlusIcon, ShieldCheckIcon, XIcon } from "lucide-react";
import { useId, useState } from "react";
import { useTranslation } from "react-i18next";

import { api } from "~/api/client";
import { ErrorAlert } from "~/components/ErrorAlert";
import { Badge } from "~/components/ui/badge";
import { Button } from "~/components/ui/button";
import {
  Card,
  CardContent,
  CardDescription,
  CardFooter,
  CardHeader,
  CardTitle,
} from "~/components/ui/card";
import { Field, FieldDescription, FieldLabel } from "~/components/ui/field";
import { Input } from "~/components/ui/input";
import { Spinner } from "~/components/ui/spinner";
import { Switch } from "~/components/ui/switch";
import { Textarea } from "~/components/ui/textarea";
import { toast } from "~/components/ui/toast";
import { tenantKeys, tenantQuery } from "~/features/tenants/api";
import { useApiMutation } from "~/hooks/useApiMutation";

type Policy = components["schemas"]["TenantSecurityPolicy"];
type PiiConfig = components["schemas"]["ModelGatewayPiiConfig"];
type PiiTestResult = components["schemas"]["TestModelGatewayPiiResponse"];

const PII_CATEGORIES = [
  "emails",
  "phones",
  "ips",
  "secrets",
  "credit_cards",
  "national_ids",
] as const;

type PiiCategoryKey = (typeof PII_CATEGORIES)[number];

type NormalizedPiiForm = {
  emails: boolean;
  phones: boolean;
  ips: boolean;
  secrets: boolean;
  credit_cards: boolean;
  national_ids: boolean;
  custom_terms: string[];
  allowlist_terms: string[];
};

function fromPolicyConfig(cfg: PiiConfig | undefined): NormalizedPiiForm {
  return {
    emails: cfg?.emails ?? true,
    phones: cfg?.phones ?? true,
    ips: cfg?.ips ?? false,
    secrets: cfg?.secrets ?? true,
    credit_cards: cfg?.credit_cards ?? true,
    national_ids: cfg?.national_ids ?? true,
    custom_terms: [...(cfg?.custom_terms ?? [])],
    allowlist_terms: [...(cfg?.allowlist_terms ?? [])],
  };
}

function sameForm(a: NormalizedPiiForm, b: NormalizedPiiForm): boolean {
  return (
    a.emails === b.emails &&
    a.phones === b.phones &&
    a.ips === b.ips &&
    a.secrets === b.secrets &&
    a.credit_cards === b.credit_cards &&
    a.national_ids === b.national_ids &&
    a.custom_terms.length === b.custom_terms.length &&
    a.custom_terms.every((v, i) => v === b.custom_terms[i]) &&
    a.allowlist_terms.length === b.allowlist_terms.length &&
    a.allowlist_terms.every((v, i) => v === b.allowlist_terms[i])
  );
}

export function PIIMaskingSection({ tenant }: { tenant: string }) {
  const detail = useQuery(tenantQuery(tenant));
  if (detail.isError)
    return <ErrorAlert error={detail.error} onRetry={() => void detail.refetch()} />;
  if (!detail.data) {
    return (
      <div className="flex items-center justify-center py-12">
        <Spinner />
      </div>
    );
  }
  return <PIIMaskingEditor tenant={tenant} policy={detail.data.security_policy} />;
}

function PIIMaskingEditor({ tenant, policy }: { tenant: string; policy: Policy }) {
  const { t, i18n } = useTranslation(["modelGateway", "common"]);
  const id = useId();
  const initialEnabled = policy.model_gateway_pii_masking ?? false;
  const initialForm = fromPolicyConfig(policy.model_gateway_pii_config);
  const policySig = JSON.stringify({ on: initialEnabled, cfg: initialForm });

  const [prevSig, setPrevSig] = useState(policySig);
  const [enabled, setEnabled] = useState(initialEnabled);
  const [cfg, setCfg] = useState<NormalizedPiiForm>(initialForm);
  const [customDraft, setCustomDraft] = useState("");
  const [allowDraft, setAllowDraft] = useState("");
  const [sampleText, setSampleText] = useState("");
  const [testResult, setTestResult] = useState<PiiTestResult | null>(null);

  if (policySig !== prevSig) {
    setPrevSig(policySig);
    setEnabled(initialEnabled);
    setCfg(initialForm);
  }

  const dirty = enabled !== initialEnabled || !sameForm(cfg, initialForm);

  const save = useApiMutation({
    mutationFn: () =>
      api.tenants.setSecurityPolicy({
        path: { tenant },
        body: {
          ...policy,
          model_gateway_pii_masking: enabled,
          model_gateway_pii_config: cfg,
        },
      }),
    invalidate: [tenantKeys.detail(tenant)],
    success: t("modelGateway:piiPage.saved"),
    toastError: false,
  });

  const dryRun = useApiMutation({
    mutationFn: () =>
      api.modelGatewayPolicies.testModelGatewayPiiMasking({
        headers: { "X-OpenGent-Tenant": tenant },
        body: {
          text: sampleText,
          config: cfg,
        },
      }),
    onSuccess: (res) => setTestResult(res),
    toastError: false,
  });

  const addTerm = (kind: "custom_terms" | "allowlist_terms", raw: string, reset: () => void) => {
    const trimmed = raw.trim();
    if (!trimmed) return;
    if (cfg[kind].includes(trimmed)) {
      toast.add({
        type: "warning",
        title: t("modelGateway:piiPage.duplicateTerm", { term: trimmed }),
      });
      return;
    }
    if (cfg[kind].length >= 100) {
      toast.add({ type: "warning", title: t("modelGateway:piiPage.limitReached") });
      return;
    }
    setCfg((prev) => ({ ...prev, [kind]: [...prev[kind], trimmed] }));
    reset();
  };

  const removeTerm = (kind: "custom_terms" | "allowlist_terms", term: string) => {
    setCfg((prev) => ({ ...prev, [kind]: prev[kind].filter((item) => item !== term) }));
  };

  const toggleCategory = (key: PiiCategoryKey, checked: boolean) => {
    setCfg((prev) => ({ ...prev, [key]: checked }));
  };

  return (
    <div className="grid gap-6 lg:grid-cols-5">
      <Card className="lg:col-span-3">
        <CardHeader>
          <div className="flex items-start justify-between gap-4">
            <div className="flex flex-col gap-1">
              <CardTitle className="flex items-center gap-2">
                <ShieldCheckIcon className="size-4 text-muted-foreground" />
                {t("modelGateway:piiPage.masterToggle")}
              </CardTitle>
              <CardDescription>{t("modelGateway:piiPage.masterHint")}</CardDescription>
            </div>
            <Switch
              id={`${id}-master`}
              aria-label={t("modelGateway:piiPage.masterToggle")}
              checked={enabled}
              onCheckedChange={setEnabled}
            />
          </div>
        </CardHeader>
        <CardContent className="flex flex-col gap-6">
          <div className="flex flex-col gap-3">
            <h3 className="text-sm font-medium">{t("modelGateway:piiPage.categoriesHeading")}</h3>
            <div className="grid gap-2.5 sm:grid-cols-2">
              {PII_CATEGORIES.map((cat) => (
                <label
                  key={cat}
                  htmlFor={`${id}-cat-${cat}`}
                  className="flex cursor-pointer items-center justify-between gap-3 rounded-lg border px-3 py-2.5 text-sm transition-colors hover:bg-muted/40"
                >
                  <span>{t(`modelGateway:piiPage.categories.${cat}`)}</span>
                  <Switch
                    id={`${id}-cat-${cat}`}
                    checked={cfg[cat]}
                    onCheckedChange={(v) => toggleCategory(cat, v)}
                  />
                </label>
              ))}
            </div>
          </div>

          <Field>
            <FieldLabel htmlFor={`${id}-custom`}>
              {t("modelGateway:piiPage.customTerms.label")}
            </FieldLabel>
            <FieldDescription>{t("modelGateway:piiPage.customTerms.hint")}</FieldDescription>
            <div className="flex gap-2">
              <Input
                id={`${id}-custom`}
                value={customDraft}
                placeholder={t("modelGateway:piiPage.customTerms.placeholder")}
                onChange={(e) => setCustomDraft(e.target.value)}
                onKeyDown={(e) => {
                  if (e.key === "Enter") {
                    e.preventDefault();
                    addTerm("custom_terms", customDraft, () => setCustomDraft(""));
                  }
                }}
              />
              <Button
                type="button"
                variant="outline"
                disabled={!customDraft.trim()}
                onClick={() => addTerm("custom_terms", customDraft, () => setCustomDraft(""))}
              >
                <PlusIcon data-icon="inline-start" />
                {t("modelGateway:piiPage.customTerms.add")}
              </Button>
            </div>
            {cfg.custom_terms.length === 0 ? (
              <p className="text-xs text-muted-foreground">
                {t("modelGateway:piiPage.customTerms.empty")}
              </p>
            ) : (
              <div className="flex flex-wrap gap-1.5 pt-1">
                {cfg.custom_terms.map((term) => (
                  <Badge key={term} variant="secondary" className="gap-1 font-mono text-xs">
                    <span>{term}</span>
                    <button
                      type="button"
                      aria-label={t("common:actions.delete")}
                      className="rounded-xs hover:text-destructive"
                      onClick={() => removeTerm("custom_terms", term)}
                    >
                      <XIcon className="size-3" />
                    </button>
                  </Badge>
                ))}
              </div>
            )}
          </Field>

          <Field>
            <FieldLabel htmlFor={`${id}-allow`}>
              {t("modelGateway:piiPage.allowlistTerms.label")}
            </FieldLabel>
            <FieldDescription>{t("modelGateway:piiPage.allowlistTerms.hint")}</FieldDescription>
            <div className="flex gap-2">
              <Input
                id={`${id}-allow`}
                value={allowDraft}
                placeholder={t("modelGateway:piiPage.allowlistTerms.placeholder")}
                onChange={(e) => setAllowDraft(e.target.value)}
                onKeyDown={(e) => {
                  if (e.key === "Enter") {
                    e.preventDefault();
                    addTerm("allowlist_terms", allowDraft, () => setAllowDraft(""));
                  }
                }}
              />
              <Button
                type="button"
                variant="outline"
                disabled={!allowDraft.trim()}
                onClick={() => addTerm("allowlist_terms", allowDraft, () => setAllowDraft(""))}
              >
                <PlusIcon data-icon="inline-start" />
                {t("modelGateway:piiPage.allowlistTerms.add")}
              </Button>
            </div>
            {cfg.allowlist_terms.length === 0 ? (
              <p className="text-xs text-muted-foreground">
                {t("modelGateway:piiPage.allowlistTerms.empty")}
              </p>
            ) : (
              <div className="flex flex-wrap gap-1.5 pt-1">
                {cfg.allowlist_terms.map((term) => (
                  <Badge key={term} variant="outline" className="gap-1 font-mono text-xs">
                    <span>{term}</span>
                    <button
                      type="button"
                      aria-label={t("common:actions.delete")}
                      className="rounded-xs hover:text-destructive"
                      onClick={() => removeTerm("allowlist_terms", term)}
                    >
                      <XIcon className="size-3" />
                    </button>
                  </Badge>
                ))}
              </div>
            )}
          </Field>
          {save.error ? <ErrorAlert error={save.error} /> : null}
        </CardContent>
        <CardFooter className="justify-end border-t pt-4">
          <Button type="button" disabled={!dirty || save.isPending} onClick={() => save.mutate()}>
            {save.isPending ? <Spinner data-icon="inline-start" /> : null}
            {t("common:actions.save")}
          </Button>
        </CardFooter>
      </Card>

      <Card className="lg:col-span-2">
        <CardHeader>
          <CardTitle>{t("modelGateway:piiPage.tryIt.title")}</CardTitle>
          <CardDescription>{t("modelGateway:piiPage.tryIt.description")}</CardDescription>
        </CardHeader>
        <CardContent className="flex flex-col gap-4">
          <Field>
            <FieldLabel htmlFor={`${id}-sample`}>
              {t("modelGateway:piiPage.tryIt.inputLabel")}
            </FieldLabel>
            <Textarea
              id={`${id}-sample`}
              rows={5}
              value={sampleText}
              placeholder={t("modelGateway:piiPage.tryIt.inputPlaceholder")}
              onChange={(e) => setSampleText(e.target.value)}
            />
          </Field>
          <div>
            <Button
              type="button"
              variant="secondary"
              disabled={!sampleText.trim() || dryRun.isPending}
              onClick={() => dryRun.mutate()}
            >
              {dryRun.isPending ? (
                <Spinner data-icon="inline-start" />
              ) : (
                <PlayIcon data-icon="inline-start" />
              )}
              {t("modelGateway:piiPage.tryIt.run")}
            </Button>
          </div>
          {dryRun.isError ? <ErrorAlert error={dryRun.error} /> : null}
          {testResult ? (
            <div className="flex flex-col gap-2 rounded-lg border bg-muted/30 p-3">
              <div className="flex flex-wrap items-center justify-between gap-2 text-xs">
                <span className="font-medium">{t("modelGateway:piiPage.tryIt.resultLabel")}</span>
                <Badge variant={testResult.replacement_count > 0 ? "default" : "secondary"}>
                  {t("modelGateway:piiPage.tryIt.replacements", {
                    count: testResult.replacement_count,
                  })}
                </Badge>
              </div>
              <pre className="max-h-48 overflow-auto rounded-md bg-background p-2.5 font-mono text-xs whitespace-pre-wrap break-all">
                {testResult.masked_text}
              </pre>
              {testResult.categories_hit.length > 0 ? (
                <div className="flex flex-wrap items-center gap-1.5 text-xs">
                  <span className="text-muted-foreground">
                    {t("modelGateway:piiPage.tryIt.categoriesHit")}
                  </span>
                  {testResult.categories_hit.map((cat) => {
                    const key = `modelGateway:piiPage.categories.${cat}`;
                    const label = i18n.exists(key) ? t(key as never) : cat;
                    return (
                      <Badge key={cat} variant="outline" className="text-[11px]">
                        {label}
                      </Badge>
                    );
                  })}
                </div>
              ) : (
                <p className="text-xs text-muted-foreground">
                  {t("modelGateway:piiPage.tryIt.noMatches")}
                </p>
              )}
            </div>
          ) : null}
        </CardContent>
      </Card>
    </div>
  );
}
