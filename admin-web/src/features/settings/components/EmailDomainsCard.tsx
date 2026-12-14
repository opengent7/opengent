import type { components } from "@opengent/sdk";
import { useQuery } from "@tanstack/react-query";
import { useState } from "react";
import { useTranslation } from "react-i18next";
import { z } from "zod";

import { isApiError } from "~/api/errors";
import { ConfirmDialog } from "~/components/ConfirmDialog";
import { ErrorAlert } from "~/components/ErrorAlert";
import { Badge } from "~/components/ui/badge";
import { Button } from "~/components/ui/button";
import { Card, CardContent, CardHeader, CardTitle } from "~/components/ui/card";
import { Empty, EmptyHeader, EmptyTitle } from "~/components/ui/empty";
import { Field, FieldDescription, FieldError, FieldGroup, FieldLabel } from "~/components/ui/field";
import { Input } from "~/components/ui/input";
import { Skeleton } from "~/components/ui/skeleton";
import { Switch } from "~/components/ui/switch";
import { domainsQuery, ssoQuery, useDomainMutations } from "~/features/settings/api";
import { useApiMutation } from "~/hooks/useApiMutation";

type Domain = components["schemas"]["TenantDomain"];
type EmailDomainsCardProps = { tenantId: string; tenantSlug?: string };
const domainSchema = z.hostname().refine((v) => v.includes("."));

export function EmailDomainsCard({ tenantId, tenantSlug }: EmailDomainsCardProps) {
  const { t } = useTranslation(["settings", "common"]);
  const query = useQuery(domainsQuery(tenantId));
  const sso = useQuery({
    ...ssoQuery(tenantSlug ?? ""),
    enabled: Boolean(tenantSlug),
  });
  const ssoDisabled = Boolean(tenantSlug) && sso.isSuccess && !sso.data?.enabled;
  const mutations = useDomainMutations(tenantId);
  const [domain, setDomain] = useState("");
  const [deleting, setDeleting] = useState<Domain | null>(null);
  const [feedback, setFeedback] = useState<{
    id: string;
    error: unknown;
    expected?: boolean;
  } | null>(null);
  const copy = useApiMutation({
    mutationFn: (text: string) => navigator.clipboard.writeText(text),
    success: t("settings:domains.copied"),
  });
  const update = async (row: Domain, body: { auto_join?: boolean; require_sso?: boolean }) => {
    setFeedback(null);
    try {
      await mutations.update.mutateAsync({ domain: row, body });
    } catch (error) {
      setFeedback({ id: row.id, error });
    }
  };
  const trimmedDomain = domain.trim().toLowerCase();
  const domainValid = domainSchema.safeParse(trimmedDomain).success;
  const domainInvalid = trimmedDomain !== "" && !domainValid;
  return (
    <Card>
      <CardHeader>
        <CardTitle>{t("settings:domains.title")}</CardTitle>
      </CardHeader>
      <CardContent className="flex flex-col gap-5">
        <FieldGroup>
          <Field data-invalid={domainInvalid}>
            <FieldLabel htmlFor="email-domain">{t("settings:domains.domain")}</FieldLabel>
            <div className="flex gap-2">
              <Input
                id="email-domain"
                value={domain}
                aria-invalid={domainInvalid}
                placeholder={t("settings:domains.placeholder")}
                onChange={(e) => setDomain(e.target.value)}
              />
              <Button
                disabled={!domainValid || mutations.add.isPending}
                onClick={async () => {
                  try {
                    await mutations.add.mutateAsync(trimmedDomain);
                    setDomain("");
                  } catch {
                    /* Mutation displays the API error. */
                  }
                }}
              >
                {t("common:actions.add")}
              </Button>
            </div>
            {domainInvalid ? <FieldError>{t("settings:domains.invalid")}</FieldError> : null}
            {mutations.add.error ? <ErrorAlert error={mutations.add.error} /> : null}
          </Field>
        </FieldGroup>
        {query.isPending ? (
          <Skeleton className="h-32" />
        ) : query.isError ? (
          <>
            <ErrorAlert error={query.error} />
            <Button variant="outline" onClick={() => void query.refetch()}>
              {t("common:actions.retry")}
            </Button>
          </>
        ) : query.data.items.length === 0 ? (
          <Empty>
            <EmptyHeader>
              <EmptyTitle>{t("settings:domains.empty")}</EmptyTitle>
            </EmptyHeader>
          </Empty>
        ) : (
          query.data.items.map((row) => (
            <div key={row.id} className="flex max-w-2xl flex-col gap-3 border-t pt-4">
              <div className="flex flex-wrap items-center justify-between gap-2">
                <span className="font-mono font-medium">{row.domain}</span>
                <Badge variant={row.status === "verified" ? "default" : "secondary"}>
                  {t(`settings:domains.status.${row.status}`)}
                </Badge>
              </div>
              <FieldGroup>
                {(["txt_record_name", "txt_record_value"] as const).map((key) => (
                  <Field key={key}>
                    <FieldLabel htmlFor={`${row.id}-${key}`}>
                      {t(`settings:domains.${key}`)}
                    </FieldLabel>
                    <div className="flex gap-2">
                      <Input
                        id={`${row.id}-${key}`}
                        value={row[key]}
                        readOnly
                        className="font-mono"
                      />
                      <Button
                        variant="outline"
                        className="shrink-0"
                        onClick={() => copy.mutate(row[key])}
                      >
                        {t("settings:domains.copy", { field: t(`settings:domains.${key}`) })}
                      </Button>
                    </div>
                  </Field>
                ))}
                <Field orientation="horizontal">
                  <FieldLabel htmlFor={`${row.id}-join`}>
                    {t("settings:domains.autoJoin")}
                  </FieldLabel>
                  <Switch
                    id={`${row.id}-join`}
                    checked={row.auto_join}
                    disabled={row.status !== "verified" || mutations.update.isPending}
                    onCheckedChange={(checked) => void update(row, { auto_join: checked })}
                  />
                </Field>
                <Field orientation="horizontal">
                  <FieldLabel htmlFor={`${row.id}-sso`}>
                    {t("settings:domains.requireSSO")}
                  </FieldLabel>
                  <Switch
                    id={`${row.id}-sso`}
                    checked={row.require_sso}
                    disabled={
                      row.status !== "verified" ||
                      mutations.update.isPending ||
                      (!row.require_sso && ssoDisabled)
                    }
                    onCheckedChange={(checked) => void update(row, { require_sso: checked })}
                  />
                </Field>
                <FieldDescription>
                  {ssoDisabled
                    ? t("settings:domains.ssoDisabledHint")
                    : t("settings:domains.policyHelp")}
                </FieldDescription>
              </FieldGroup>
              {feedback?.id === row.id ? (
                <>
                  <ErrorAlert
                    error={feedback.error}
                    message={
                      isApiError(feedback.error, "INVALID_STATE") && !feedback.expected
                        ? t("settings:domains.ssoRequired")
                        : undefined
                    }
                  />
                  {feedback.expected ? (
                    <p role="alert" className="text-xs text-muted-foreground">
                      {t("settings:domains.expected", {
                        name: row.txt_record_name,
                        value: row.txt_record_value,
                      })}
                    </p>
                  ) : null}
                </>
              ) : null}
              <div className="flex justify-end gap-2">
                {row.status === "pending" ? (
                  <Button
                    variant="outline"
                    disabled={mutations.verify.isPending}
                    onClick={async () => {
                      setFeedback(null);
                      try {
                        await mutations.verify.mutateAsync(row);
                      } catch (error) {
                        setFeedback({ id: row.id, error, expected: true });
                      }
                    }}
                  >
                    {t("settings:domains.verify")}
                  </Button>
                ) : null}
                <Button variant="destructive-outline" onClick={() => setDeleting(row)}>
                  {t("common:actions.delete")}
                </Button>
              </div>
            </div>
          ))
        )}
      </CardContent>
      {deleting ? (
        <ConfirmDialog
          open
          onOpenChange={(open) => !open && setDeleting(null)}
          title={t("settings:domains.deleteTitle")}
          description={t("settings:domains.deleteDescription", { domain: deleting.domain })}
          confirmLabel={t("common:actions.delete")}
          destructive
          onConfirm={() => mutations.remove.mutateAsync(deleting)}
        />
      ) : null}
    </Card>
  );
}
