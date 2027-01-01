import type { components } from "@opengent/sdk";
import { useQuery } from "@tanstack/react-query";
import { ChevronLeftIcon, ChevronRightIcon, InfoIcon } from "~/components/icons";
import { useState } from "react";
import { useTranslation } from "react-i18next";
import { z } from "zod";

import { api } from "~/api/client";
import { isApiError } from "~/api/errors";
import { AdvancedSection } from "~/components/AdvancedSection";
import { ConfirmDialog } from "~/components/ConfirmDialog";
import { CopyButton } from "~/components/CopyButton";
import { ErrorAlert } from "~/components/ErrorAlert";
import { Alert, AlertDescription } from "~/components/ui/alert";
import { Badge } from "~/components/ui/badge";
import { Button } from "~/components/ui/button";
import { Card, CardContent, CardDescription, CardHeader, CardTitle } from "~/components/ui/card";
import { Empty, EmptyHeader, EmptyTitle } from "~/components/ui/empty";
import { Field, FieldError, FieldGroup, FieldLabel } from "~/components/ui/field";
import { Input } from "~/components/ui/input";
import { Skeleton } from "~/components/ui/skeleton";
import { Switch } from "~/components/ui/switch";
import {
  domainsPageQuery,
  settingsKeys,
  ssoQuery,
  useDomainMutations,
} from "~/features/settings/api";
import { useApiMutation } from "~/hooks/useApiMutation";
import { prevOf, useCursorPage } from "~/hooks/useCursorPage";

type Domain = components["schemas"]["TenantDomain"];
type EmailDomainsCardProps = { tenantId: string; tenantSlug?: string };
const domainSchema = z.hostname().refine((v) => v.includes("."));

function AddDomainForm({ tenantId }: { tenantId: string }) {
  const { t } = useTranslation(["settings", "common"]);
  const [domain, setDomain] = useState("");
  const add = useApiMutation({
    mutationFn: (value: string) =>
      api.domains.createTenant({
        headers: { "X-OpenGent-Tenant": tenantId },
        body: { domain: value },
      }),
    invalidate: [settingsKeys.domains(tenantId)],
    toastError: false,
  });
  const trimmedDomain = domain.trim().toLowerCase();
  const domainValid = domainSchema.safeParse(trimmedDomain).success;
  const domainInvalid = trimmedDomain !== "" && !domainValid;
  return (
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
            disabled={!domainValid || add.isPending}
            onClick={async () => {
              try {
                await add.mutateAsync(trimmedDomain);
                setDomain("");
              } catch {}
            }}
          >
            {t("common:actions.add")}
          </Button>
        </div>
        {domainInvalid ? <FieldError>{t("settings:domains.invalid")}</FieldError> : null}
        {add.error ? <ErrorAlert error={add.error} /> : null}
      </Field>
    </FieldGroup>
  );
}

function DomainTxtRecords({ row }: { row: Domain }) {
  const { t } = useTranslation("settings");
  return (
    <div className="flex flex-col gap-3">
      {(["txt_record_name", "txt_record_value"] as const).map((key) => (
        <Field key={key}>
          <FieldLabel htmlFor={`${row.id}-${key}`}>{t(`domains.${key}`)}</FieldLabel>
          <div className="flex items-center gap-1.5">
            <Input id={`${row.id}-${key}`} value={row[key]} readOnly className="font-mono" />
            <CopyButton
              value={row[key]}
              label={t(`domains.${key}`)}
              size="icon-sm"
              successToast={t("domains.copied")}
            />
          </div>
        </Field>
      ))}
    </div>
  );
}

export function EmailDomainsCard({ tenantId, tenantSlug }: EmailDomainsCardProps) {
  const { t } = useTranslation(["settings", "common"]);
  const [cursorState, setCursorState] = useState<{ tenantId: string; cursor?: string }>({
    tenantId,
  });
  const cursor = cursorState.tenantId === tenantId ? cursorState.cursor : undefined;
  const setCursor = (next: string | undefined) => setCursorState({ tenantId, cursor: next });
  const paginationScope = ["settings-domains", tenantId];
  const query = useQuery(domainsPageQuery(tenantId, cursor));
  const pagination = useCursorPage(
    cursor,
    setCursor,
    query.data?.next_page_token,
    query.isPlaceholderData,
    paginationScope,
  );
  const sso = useQuery({
    ...ssoQuery(tenantSlug ?? ""),
    enabled: Boolean(tenantSlug),
  });
  const ssoDisabled = Boolean(tenantSlug) && sso.isSuccess && !sso.data?.enabled;
  const mutations = useDomainMutations(tenantId);
  const [deleting, setDeleting] = useState<Domain | null>(null);
  const [feedback, setFeedback] = useState<{
    id: string;
    error: unknown;
    expected?: boolean;
  } | null>(null);

  if (
    cursor !== undefined &&
    query.isSuccess &&
    !query.isFetching &&
    !query.isPlaceholderData &&
    query.data.items.length === 0
  ) {
    setCursorState({ tenantId, cursor: prevOf(cursor, paginationScope) });
  }

  const update = async (row: Domain, body: { auto_join?: boolean; require_sso?: boolean }) => {
    setFeedback(null);
    try {
      await mutations.update.mutateAsync({ domain: row, body });
    } catch (error) {
      setFeedback({ id: row.id, error });
    }
  };
  const items = query.data?.items ?? [];
  return (
    <Card>
      <CardHeader>
        <CardTitle>{t("settings:domains.title")}</CardTitle>
        <CardDescription>{t("settings:domains.description")}</CardDescription>
      </CardHeader>
      <CardContent className="flex flex-col gap-5">
        <AddDomainForm tenantId={tenantId} />
        {ssoDisabled && items.length > 0 ? (
          <Alert data-testid="domains-sso-disabled-alert">
            <InfoIcon />
            <AlertDescription>{t("settings:domains.ssoDisabledHint")}</AlertDescription>
          </Alert>
        ) : null}
        {query.isPending ? (
          <Skeleton className="h-32" />
        ) : query.isError ? (
          <>
            <ErrorAlert error={query.error} />
            <Button variant="outline" onClick={() => void query.refetch()}>
              {t("common:actions.retry")}
            </Button>
          </>
        ) : items.length === 0 ? (
          <Empty>
            <EmptyHeader>
              <EmptyTitle>{t("settings:domains.empty")}</EmptyTitle>
            </EmptyHeader>
          </Empty>
        ) : (
          <>
            {items.map((row) => (
              <div key={row.id} className="flex flex-col gap-3 border-t pt-4">
                <div className="flex flex-wrap items-center justify-between gap-2">
                  <span className="font-mono font-medium">{row.domain}</span>
                  <Badge variant={row.status === "verified" ? "default" : "secondary"}>
                    {t(`settings:domains.status.${row.status}`)}
                  </Badge>
                </div>
                <FieldGroup>
                  {row.status === "verified" ? (
                    <AdvancedSection
                      borderless
                      title={t("settings:domains.dnsRecordDetails")}
                      defaultOpen={false}
                    >
                      <DomainTxtRecords row={row} />
                    </AdvancedSection>
                  ) : (
                    <DomainTxtRecords row={row} />
                  )}
                  <Field orientation="horizontal">
                    <FieldLabel htmlFor={`${row.id}-join`}>
                      {t("settings:domains.autoJoin")}
                    </FieldLabel>
                    <Switch
                      id={`${row.id}-join`}
                      checked={row.auto_join}
                      disabled={
                        row.status !== "verified" ||
                        mutations.update.isPending ||
                        (!row.auto_join && ssoDisabled)
                      }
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
            ))}
            {pagination.hasPrev || pagination.hasNext ? (
              <div className="flex items-center justify-end gap-2 border-t pt-4">
                <Button
                  variant="outline"
                  size="sm"
                  disabled={!pagination.hasPrev || query.isFetching}
                  onClick={pagination.onPrev}
                >
                  <ChevronLeftIcon data-icon="inline-start" />
                  {t("common:table.prev")}
                </Button>
                <Button
                  variant="outline"
                  size="sm"
                  disabled={!pagination.hasNext || query.isFetching}
                  onClick={pagination.onNext}
                >
                  {t("common:table.next")}
                  <ChevronRightIcon data-icon="inline-end" />
                </Button>
              </div>
            ) : null}
          </>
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
          onConfirm={async () => {
            const wasLastOnPage = items.length <= 1 && cursor !== undefined;
            await mutations.remove.mutateAsync(deleting);
            if (wasLastOnPage) {
              setCursor(prevOf(cursor, paginationScope));
            }
          }}
        />
      ) : null}
    </Card>
  );
}
