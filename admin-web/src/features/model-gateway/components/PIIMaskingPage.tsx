import type { components } from "@opengent/sdk";
import { useQuery } from "@tanstack/react-query";
import { useBlocker } from "@tanstack/react-router";
import { PlayIcon, PlusIcon, XIcon } from "~/components/icons";
import { useEffect, useId, useState } from "react";
import { useTranslation } from "react-i18next";

import { api } from "~/api/client";
import { ConfirmDialog } from "~/components/ConfirmDialog";
import { ErrorAlert } from "~/components/ErrorAlert";
import { Alert, AlertDescription } from "~/components/ui/alert";
import { Badge } from "~/components/ui/badge";
import { Button } from "~/components/ui/button";
import {
  Card,
  CardAction,
  CardContent,
  CardDescription,
  CardFooter,
  CardHeader,
  CardTitle,
} from "~/components/ui/card";
import { Field, FieldDescription, FieldLabel } from "~/components/ui/field";
import { Input } from "~/components/ui/input";
import { Skeleton } from "~/components/ui/skeleton";
import { Spinner } from "~/components/ui/spinner";
import { Switch } from "~/components/ui/switch";
import { Textarea } from "~/components/ui/textarea";
import { toast } from "~/components/ui/toast";
import { tenantKeys, tenantQuery } from "~/features/tenants/api";
import { useApiMutation } from "~/hooks/useApiMutation";
import { cn } from "~/lib/utils";

type Policy = components["schemas"]["TenantSecurityPolicy"];
type PiiConfig = components["schemas"]["ModelGatewayPiiConfig"];
type PiiTestResult = components["schemas"]["TestModelGatewayPiiResponse"];

const MAX_PII_TERMS = 100;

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

function parseTermDraft(raw: string): string[] {
  const seen = new Set<string>();
  const out: string[] = [];
  for (const part of raw.split(/[,，\r\n]+/)) {
    const trimmed = part.trim();
    if (!trimmed || seen.has(trimmed)) continue;
    seen.add(trimmed);
    out.push(trimmed);
  }
  return out;
}

function mergeTermList(
  existing: readonly string[],
  raw: string,
): { next: string[]; addedCount: number; duplicateOnly: string | null; hitLimit: boolean } {
  const candidates = parseTermDraft(raw);
  if (candidates.length === 0) {
    return { next: [...existing], addedCount: 0, duplicateOnly: null, hitLimit: false };
  }
  const next = [...existing];
  const seen = new Set(existing);
  let addedCount = 0;
  let hitLimit = false;
  for (const term of candidates) {
    if (seen.has(term)) continue;
    if (next.length >= MAX_PII_TERMS) {
      hitLimit = true;
      break;
    }
    seen.add(term);
    next.push(term);
    addedCount += 1;
  }
  const duplicateOnly =
    addedCount === 0 && !hitLimit && candidates.length === 1 ? candidates[0]! : null;
  return { next, addedCount, duplicateOnly, hitLimit };
}

function mergeDraftsIntoForm(
  cfg: NormalizedPiiForm,
  customDraft: string,
  allowDraft: string,
): NormalizedPiiForm {
  const custom = mergeTermList(cfg.custom_terms, customDraft);
  const allow = mergeTermList(cfg.allowlist_terms, allowDraft);
  if (custom.addedCount === 0 && allow.addedCount === 0) return cfg;
  return {
    ...cfg,
    custom_terms: custom.next,
    allowlist_terms: allow.next,
  };
}

function TermListField({
  id,
  label,
  hint,
  placeholder,
  addLabel,
  emptyText,
  removeLabel,
  badgeVariant,
  terms,
  draft,
  onDraftChange,
  onAdd,
  onBulkAdd,
  onRemove,
}: {
  id: string;
  label: string;
  hint: string;
  placeholder: string;
  addLabel: string;
  emptyText: string;
  removeLabel: string;
  badgeVariant: "secondary" | "outline";
  terms: readonly string[];
  draft: string;
  onDraftChange: (value: string) => void;
  onAdd: () => void;
  onBulkAdd: (raw: string) => void;
  onRemove: (term: string) => void;
}) {
  return (
    <Field>
      <FieldLabel htmlFor={id}>{label}</FieldLabel>
      <FieldDescription>{hint}</FieldDescription>
      <div className="flex gap-2">
        <Input
          id={id}
          value={draft}
          placeholder={placeholder}
          onChange={(e) => onDraftChange(e.target.value)}
          onPaste={(e) => {
            const pasted = e.clipboardData.getData("text");
            if (/[,，\r\n]/.test(pasted)) {
              e.preventDefault();
              onBulkAdd(draft ? `${draft}\n${pasted}` : pasted);
            }
          }}
          onKeyDown={(e) => {
            if (e.key === "Enter") {
              e.preventDefault();
              onAdd();
            }
          }}
        />
        <Button type="button" variant="outline" disabled={!draft.trim()} onClick={onAdd}>
          <PlusIcon data-icon="inline-start" />
          {addLabel}
        </Button>
      </div>
      {terms.length === 0 ? (
        <p className="text-xs text-muted-foreground">{emptyText}</p>
      ) : (
        <div className="flex flex-wrap gap-1.5 pt-1">
          {terms.map((term) => (
            <Badge key={term} variant={badgeVariant} className="gap-1 font-mono text-xs">
              <span>{term}</span>
              <button
                type="button"
                aria-label={removeLabel}
                className="rounded-xs hover:text-destructive"
                onClick={() => onRemove(term)}
              >
                <XIcon className="size-3" />
              </button>
            </Badge>
          ))}
        </div>
      )}
    </Field>
  );
}

export function PIIMaskingSection({
  tenant,
  onDirtyChange,
}: {
  tenant: string;
  onDirtyChange?: (dirty: boolean) => void;
}) {
  const detail = useQuery(tenantQuery(tenant));
  if (detail.isError)
    return <ErrorAlert error={detail.error} onRetry={() => void detail.refetch()} />;
  if (!detail.data) {
    return <Skeleton className="h-96" />;
  }
  return (
    <PIIMaskingEditor
      tenant={tenant}
      policy={detail.data.security_policy}
      onDirtyChange={onDirtyChange}
    />
  );
}

function PIIMaskingEditor({
  tenant,
  policy,
  onDirtyChange,
}: {
  tenant: string;
  policy: Policy;
  onDirtyChange?: (dirty: boolean) => void;
}) {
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

  const effectiveCfg = mergeDraftsIntoForm(cfg, customDraft, allowDraft);
  const hasNewDraftTerms =
    parseTermDraft(customDraft).some((term) => !cfg.custom_terms.includes(term)) ||
    parseTermDraft(allowDraft).some((term) => !cfg.allowlist_terms.includes(term));
  const dirty = enabled !== initialEnabled || !sameForm(cfg, initialForm) || hasNewDraftTerms;

  const save = useApiMutation({
    mutationFn: (nextCfg: NormalizedPiiForm) =>
      api.tenants.setSecurityPolicy({
        path: { tenant },
        body: {
          ...policy,
          model_gateway_pii_masking: enabled,
          model_gateway_pii_config: nextCfg,
        },
      }),
    invalidate: [tenantKeys.detail(tenant)],
    success: t("modelGateway:piiPage.saved"),
    toastError: false,
  });

  const blocker = useBlocker({
    shouldBlockFn: () => dirty && !save.isPending,
    enableBeforeUnload: dirty,
    withResolver: true,
  });

  useEffect(() => {
    onDirtyChange?.(dirty && !save.isPending);
    return () => onDirtyChange?.(false);
  }, [dirty, save.isPending, onDirtyChange]);

  const dryRun = useApiMutation({
    mutationFn: () =>
      api.modelGatewayPolicies.testModelGatewayPiiMasking({
        headers: { "X-OpenGent-Tenant": tenant },
        body: {
          text: sampleText,
          config: effectiveCfg,
        },
      }),
    onSuccess: (res) => setTestResult(res),
    toastError: false,
  });

  const addTerms = (kind: "custom_terms" | "allowlist_terms", raw: string, reset: () => void) => {
    const res = mergeTermList(cfg[kind], raw);
    if (res.duplicateOnly) {
      toast.add({
        type: "warning",
        title: t("modelGateway:piiPage.duplicateTerm", { term: res.duplicateOnly }),
      });
      return;
    }
    if (res.hitLimit) {
      toast.add({ type: "warning", title: t("modelGateway:piiPage.limitReached") });
    }
    if (res.addedCount > 0) {
      setCfg((prev) => ({ ...prev, [kind]: res.next }));
      reset();
    }
  };

  const handleSave = () => {
    const customRes = mergeTermList(cfg.custom_terms, customDraft);
    const allowRes = mergeTermList(cfg.allowlist_terms, allowDraft);
    if (customRes.hitLimit || allowRes.hitLimit) {
      toast.add({ type: "warning", title: t("modelGateway:piiPage.limitReached") });
    }
    const nextCfg: NormalizedPiiForm = {
      ...cfg,
      custom_terms: customRes.next,
      allowlist_terms: allowRes.next,
    };
    setCfg(nextCfg);
    if (customDraft.trim()) setCustomDraft("");
    if (allowDraft.trim()) setAllowDraft("");
    save.mutate(nextCfg);
  };

  const removeTerm = (kind: "custom_terms" | "allowlist_terms", term: string) => {
    setCfg((prev) => ({ ...prev, [kind]: prev[kind].filter((item) => item !== term) }));
  };

  const toggleCategory = (key: PiiCategoryKey, checked: boolean) => {
    setCfg((prev) => ({ ...prev, [key]: checked }));
  };

  return (
    <>
      <div className="grid gap-6 lg:grid-cols-5">
        <Card className="lg:col-span-3">
          <CardHeader>
            <CardTitle>{t("modelGateway:piiPage.masterToggle")}</CardTitle>
            <CardDescription>{t("modelGateway:piiPage.masterHint")}</CardDescription>
            <CardAction>
              <Switch
                id={`${id}-master`}
                aria-label={t("modelGateway:piiPage.masterToggle")}
                checked={enabled}
                onCheckedChange={setEnabled}
              />
            </CardAction>
          </CardHeader>
          <CardContent className="flex flex-col gap-6">
            {!enabled ? (
              <Alert data-testid="pii-master-off-note">
                <AlertDescription className="text-xs">
                  {t("modelGateway:piiPage.masterOffNote")}
                </AlertDescription>
              </Alert>
            ) : null}

            <div className={cn("flex flex-col gap-6 transition-opacity", !enabled && "opacity-75")}>
              <div className="flex flex-col gap-3">
                <h3 className="text-sm font-medium">
                  {t("modelGateway:piiPage.categoriesHeading")}
                </h3>
                <div className="grid gap-2.5 sm:grid-cols-2">
                  {PII_CATEGORIES.map((cat) => (
                    <label
                      key={cat}
                      htmlFor={`${id}-cat-${cat}`}
                      className="flex cursor-pointer items-center justify-between gap-3 rounded-lg bg-muted/30 px-3 py-2.5 text-sm transition-colors hover:bg-muted/50"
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

              <TermListField
                id={`${id}-custom`}
                label={t("modelGateway:piiPage.customTerms.label")}
                hint={t("modelGateway:piiPage.customTerms.hint")}
                placeholder={t("modelGateway:piiPage.customTerms.placeholder")}
                addLabel={t("modelGateway:piiPage.customTerms.add")}
                emptyText={t("modelGateway:piiPage.customTerms.empty")}
                removeLabel={t("common:actions.delete")}
                badgeVariant="secondary"
                terms={cfg.custom_terms}
                draft={customDraft}
                onDraftChange={setCustomDraft}
                onAdd={() => addTerms("custom_terms", customDraft, () => setCustomDraft(""))}
                onBulkAdd={(raw) => addTerms("custom_terms", raw, () => setCustomDraft(""))}
                onRemove={(term) => removeTerm("custom_terms", term)}
              />

              <TermListField
                id={`${id}-allow`}
                label={t("modelGateway:piiPage.allowlistTerms.label")}
                hint={t("modelGateway:piiPage.allowlistTerms.hint")}
                placeholder={t("modelGateway:piiPage.allowlistTerms.placeholder")}
                addLabel={t("modelGateway:piiPage.allowlistTerms.add")}
                emptyText={t("modelGateway:piiPage.allowlistTerms.empty")}
                removeLabel={t("common:actions.delete")}
                badgeVariant="outline"
                terms={cfg.allowlist_terms}
                draft={allowDraft}
                onDraftChange={setAllowDraft}
                onAdd={() => addTerms("allowlist_terms", allowDraft, () => setAllowDraft(""))}
                onBulkAdd={(raw) => addTerms("allowlist_terms", raw, () => setAllowDraft(""))}
                onRemove={(term) => removeTerm("allowlist_terms", term)}
              />
            </div>
            {save.error ? <ErrorAlert error={save.error} /> : null}
          </CardContent>
          <CardFooter className="justify-end">
            <Button type="button" disabled={!dirty || save.isPending} onClick={handleSave}>
              {save.isPending ? <Spinner data-icon="inline-start" /> : null}
              {t("common:actions.save")}
            </Button>
          </CardFooter>
        </Card>

        <Card className="lg:col-span-2">
          <CardHeader>
            <CardTitle>{t("modelGateway:piiPage.tryIt.title")}</CardTitle>
            <CardDescription>{t("modelGateway:piiPage.tryIt.draftNote")}</CardDescription>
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
              <div className="flex flex-col gap-2 rounded-lg bg-muted/30 p-3">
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
                        <Badge key={cat} variant="outline" className="text-xs">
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
      <ConfirmDialog
        open={blocker.status === "blocked"}
        onOpenChange={(open) => {
          if (!open && blocker.status === "blocked") blocker.reset();
        }}
        title={t("common:unsavedChanges.title")}
        description={t("common:unsavedChanges.description")}
        confirmLabel={t("common:unsavedChanges.discard")}
        destructive
        onConfirm={async () => {
          if (blocker.status === "blocked") blocker.proceed();
        }}
      />
    </>
  );
}
