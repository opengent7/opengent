import type { UseQueryResult } from "@tanstack/react-query";
import type { ReactNode } from "react";
import { useTranslation } from "react-i18next";

import { ErrorAlert } from "~/components/ErrorAlert";
import { Button } from "~/components/ui/button";
import { Card, CardContent, CardFooter, CardHeader, CardTitle } from "~/components/ui/card";
import { Skeleton } from "~/components/ui/skeleton";
import { Spinner } from "~/components/ui/spinner";

type QuerySettingsCardProps<T> = {
  title: ReactNode;
  query: UseQueryResult<T>;
  skeletonClassName?: string;
  testId?: string;
  children: (data: T) => ReactNode;
};

export function QuerySettingsCard<T>({
  title,
  query,
  skeletonClassName = "h-12",
  testId,
  children,
}: QuerySettingsCardProps<T>) {
  return (
    <Card data-testid={testId}>
      <CardHeader>
        <CardTitle>{title}</CardTitle>
      </CardHeader>
      {query.isPending ? (
        <CardContent>
          <Skeleton className={skeletonClassName} />
        </CardContent>
      ) : query.isError ? (
        <CardContent>
          <ErrorAlert error={query.error} onRetry={() => void query.refetch()} />
        </CardContent>
      ) : (
        children(query.data)
      )}
    </Card>
  );
}

type SettingsCardFormProps = {
  title?: ReactNode;
  testId?: string;
  canSave: boolean;
  saving: boolean;
  error?: unknown;
  onSave: () => void;
  children: ReactNode;
};

export function SettingsCardForm({
  title,
  testId,
  canSave,
  saving,
  error,
  onSave,
  children,
}: SettingsCardFormProps) {
  const { t } = useTranslation("common");
  const body = (
    <>
      <CardContent className="flex flex-col gap-4">
        {error ? <ErrorAlert error={error} /> : null}
        {children}
      </CardContent>
      <CardFooter className="justify-end">
        <Button disabled={!canSave || saving} onClick={onSave}>
          {saving ? <Spinner data-icon="inline-start" /> : null}
          {t("actions.save")}
        </Button>
      </CardFooter>
    </>
  );
  if (title === undefined) return body;
  return (
    <Card data-testid={testId}>
      <CardHeader>
        <CardTitle>{title}</CardTitle>
      </CardHeader>
      {body}
    </Card>
  );
}
