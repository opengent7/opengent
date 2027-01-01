import type { UseQueryResult } from "@tanstack/react-query";
import {
  createContext,
  type Dispatch,
  type ReactNode,
  type SetStateAction,
  useContext,
  useEffect,
  useId,
} from "react";
import { useTranslation } from "react-i18next";

import { ErrorAlert } from "~/components/ErrorAlert";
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
import { Skeleton } from "~/components/ui/skeleton";
import { Spinner } from "~/components/ui/spinner";

type DirtySetter = Dispatch<SetStateAction<readonly string[]>>;

const SettingsDirtyContext = createContext<DirtySetter | null>(null);

export function SettingsDirtyProvider({
  setDirtyIds,
  children,
}: {
  setDirtyIds: DirtySetter;
  children: ReactNode;
}) {
  return (
    <SettingsDirtyContext.Provider value={setDirtyIds}>{children}</SettingsDirtyContext.Provider>
  );
}

export function useReportDirty(dirty: boolean) {
  const setDirtyIds = useContext(SettingsDirtyContext);
  const id = useId();
  useEffect(() => {
    if (!setDirtyIds) return;
    setDirtyIds((prev) => {
      const has = prev.includes(id);
      if (dirty === has) return prev;
      return dirty ? [...prev, id] : prev.filter((x) => x !== id);
    });
    return () => {
      setDirtyIds((prev) => (prev.includes(id) ? prev.filter((x) => x !== id) : prev));
    };
  }, [setDirtyIds, id, dirty]);
}

type QuerySettingsCardProps<T> = {
  title: ReactNode;
  description?: ReactNode;
  action?: ReactNode;
  query: UseQueryResult<T>;
  skeletonClassName?: string;
  testId?: string;
  children: (data: T) => ReactNode;
};

export function QuerySettingsCard<T>({
  title,
  description,
  action,
  query,
  skeletonClassName = "h-12",
  testId,
  children,
}: QuerySettingsCardProps<T>) {
  return (
    <Card data-testid={testId}>
      <CardHeader>
        <CardTitle>{title}</CardTitle>
        {description ? <CardDescription>{description}</CardDescription> : null}
        {action ? <CardAction>{action}</CardAction> : null}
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
  description?: ReactNode;
  action?: ReactNode;
  testId?: string;
  canSave: boolean;
  canReset?: boolean;
  saving: boolean;
  error?: unknown;
  onSave: () => void;
  onReset?: () => void;
  children: ReactNode;
};

export function SettingsCardForm({
  title,
  description,
  action,
  testId,
  canSave,
  canReset,
  saving,
  error,
  onSave,
  onReset,
  children,
}: SettingsCardFormProps) {
  const { t } = useTranslation(["common", "platform"]);
  const isDirty = canReset ?? canSave;
  useReportDirty(isDirty);
  const body = (
    <>
      <CardContent className="flex flex-col gap-4">
        {error ? <ErrorAlert error={error} /> : null}
        {children}
      </CardContent>
      <CardFooter className="justify-end gap-2">
        {onReset && isDirty ? (
          <Button type="button" variant="outline" disabled={saving} onClick={onReset}>
            {t("platform:discard")}
          </Button>
        ) : null}
        <Button disabled={!canSave || saving} onClick={onSave}>
          {saving ? <Spinner data-icon="inline-start" /> : null}
          {t("common:actions.save")}
        </Button>
      </CardFooter>
    </>
  );
  if (title === undefined) return body;
  return (
    <Card data-testid={testId}>
      <CardHeader>
        <CardTitle>{title}</CardTitle>
        {description ? <CardDescription>{description}</CardDescription> : null}
        {action ? <CardAction>{action}</CardAction> : null}
      </CardHeader>
      {body}
    </Card>
  );
}
