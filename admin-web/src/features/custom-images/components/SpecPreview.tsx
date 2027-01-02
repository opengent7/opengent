import { useQuery } from "@tanstack/react-query";
import { CircleAlertIcon, CircleCheckIcon } from "~/components/icons";
import { memo, useEffect, useRef, useState } from "react";
import { useTranslation } from "react-i18next";

import { ErrorAlert } from "~/components/ErrorAlert";
import { Alert, AlertDescription, AlertTitle } from "~/components/ui/alert";
import { Card, CardContent, CardHeader, CardTitle } from "~/components/ui/card";
import { Skeleton } from "~/components/ui/skeleton";
import { Spinner } from "~/components/ui/spinner";
import { type CustomImageSpec, renderQuery } from "~/features/custom-images/api";
import { DockerfileViewer } from "~/features/custom-images/components/DockerfileViewer";
import { imageErrorMessage } from "~/features/custom-images/errors";

function sameStringList(a: readonly string[] | undefined, b: readonly string[] | undefined) {
  if (a === b) return true;
  if (!a || !b || a.length !== b.length) return false;
  for (let i = 0; i < a.length; i++) {
    if (a[i] !== b[i]) return false;
  }
  return true;
}

function sameStringRecord(
  a: Record<string, string> | undefined,
  b: Record<string, string> | undefined,
) {
  if (a === b) return true;
  if (!a || !b) return false;
  const keysA = Object.keys(a);
  const keysB = Object.keys(b);
  if (keysA.length !== keysB.length) return false;
  for (let i = 0; i < keysA.length; i++) {
    const k = keysA[i]!;
    if (!Object.prototype.hasOwnProperty.call(b, k) || a[k] !== b[k]) return false;
  }
  return true;
}

function sameFiles(a: CustomImageSpec["files"], b: CustomImageSpec["files"]) {
  if (a === b) return true;
  if (!a || !b || a.length !== b.length) return false;
  for (let i = 0; i < a.length; i++) {
    const x = a[i]!;
    const y = b[i]!;
    if (x.path !== y.path || x.content !== y.content || x.mode !== y.mode) {
      return false;
    }
  }
  return true;
}

export function sameCustomImageSpec(a: CustomImageSpec, b: CustomImageSpec): boolean {
  if (a === b) return true;
  return (
    a.version === b.version &&
    sameStringList(a.providers, b.providers) &&
    sameStringList(a.apt, b.apt) &&
    sameStringList(a.npm, b.npm) &&
    sameStringList(a.pip, b.pip) &&
    sameStringList(a.path_prepend, b.path_prepend) &&
    sameStringRecord(a.env, b.env) &&
    sameFiles(a.files, b.files) &&
    sameStringList(a.run, b.run)
  );
}

function useDebouncedSpec(spec: CustomImageSpec, delayMs: number): CustomImageSpec {
  const [debounced, setDebounced] = useState(spec);
  const committedRef = useRef(spec);
  const pendingRef = useRef(spec);
  const timerRef = useRef<ReturnType<typeof setTimeout> | undefined>(undefined);

  useEffect(() => {
    if (delayMs <= 0) return;
    if (sameCustomImageSpec(pendingRef.current, spec)) return;
    pendingRef.current = spec;
    if (timerRef.current !== undefined) clearTimeout(timerRef.current);
    if (sameCustomImageSpec(committedRef.current, spec)) {
      timerRef.current = undefined;
      return;
    }
    timerRef.current = setTimeout(() => {
      timerRef.current = undefined;
      committedRef.current = pendingRef.current;
      setDebounced(pendingRef.current);
    }, delayMs);
  }, [spec, delayMs]);

  useEffect(
    () => () => {
      if (timerRef.current !== undefined) clearTimeout(timerRef.current);
    },
    [],
  );

  return delayMs <= 0 ? spec : debounced;
}

type SpecPreviewProps = {
  tenant: string;
  spec: CustomImageSpec;
  sticky?: boolean;
  debounceMs?: number;
};

export const SpecPreview = memo(function SpecPreview({
  tenant,
  spec,
  sticky = true,
  debounceMs = 400,
}: SpecPreviewProps) {
  const { t } = useTranslation("customImages");
  const debouncedSpec = useDebouncedSpec(spec, debounceMs);
  const query = useQuery({
    ...renderQuery(tenant, debouncedSpec),
    placeholderData: (prev) => prev,
  });
  const result = query.data;
  return (
    <Card className={sticky ? "xl:sticky xl:top-20" : undefined}>
      <CardHeader>
        <CardTitle className="flex items-center gap-2">
          {t("preview.title")}
          {query.isFetching ? (
            <Spinner className="size-3.5" aria-label={t("preview.rendering")} />
          ) : null}
        </CardTitle>
      </CardHeader>
      <CardContent className="flex flex-col gap-3">
        {query.isPending ? (
          <Skeleton className="h-48" />
        ) : query.isError ? (
          <ErrorAlert error={query.error} message={imageErrorMessage(query.error, "render")} />
        ) : result ? (
          <>
            {result.valid ? (
              <Alert>
                <CircleCheckIcon />
                <AlertTitle>{t("preview.valid")}</AlertTitle>
                <AlertDescription>
                  <span className="font-mono text-xs break-all">{result.spec_hash}</span>
                </AlertDescription>
              </Alert>
            ) : (
              <Alert variant="destructive">
                <CircleAlertIcon />
                <AlertTitle>{t("preview.invalid", { count: result.violations.length })}</AlertTitle>
                <AlertDescription>
                  <ul className="flex flex-col gap-1" aria-label={t("preview.violations")}>
                    {result.violations.map((v) => (
                      <li key={`${v.field}:${v.message}`} className="flex flex-wrap gap-x-2">
                        <span className="font-mono">{v.field}</span>
                        <span>{v.message}</span>
                      </li>
                    ))}
                  </ul>
                </AlertDescription>
              </Alert>
            )}
            {result.dockerfile ? (
              <section className="flex flex-col gap-1" aria-label={t("preview.dockerfile")}>
                <h3 className="text-xs font-medium text-muted-foreground">
                  {t("preview.dockerfile")}
                </h3>
                <DockerfileViewer
                  dockerfile={result.dockerfile}
                  className="max-h-[28rem]"
                  viewportHeight={448}
                />
              </section>
            ) : null}
            {result.profile_script ? (
              <section className="flex flex-col gap-1" aria-label={t("preview.profileScript")}>
                <h3 className="text-xs font-medium text-muted-foreground">
                  {t("preview.profileScript")}
                </h3>
                <DockerfileViewer
                  dockerfile={result.profile_script}
                  className="max-h-48"
                  viewportHeight={192}
                />
              </section>
            ) : null}
          </>
        ) : null}
      </CardContent>
    </Card>
  );
});
