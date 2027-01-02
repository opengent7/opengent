import { useQuery } from "@tanstack/react-query";
import { PencilIcon } from "~/components/icons";
import { type ComponentProps, useState } from "react";
import { useTranslation } from "react-i18next";

import { CopyButton } from "~/components/CopyButton";
import { ErrorAlert } from "~/components/ErrorAlert";
import { LazyPanelBoundary, type LazyPanelLoader } from "~/components/LazyPanelBoundary";
import { StatusBadge } from "~/components/StatusBadge";
import { Button } from "~/components/ui/button";
import { Card, CardAction, CardContent, CardHeader, CardTitle } from "~/components/ui/card";
import { Skeleton } from "~/components/ui/skeleton";
import { type CustomImage, revisionsQuery } from "~/features/custom-images/api";
import { DockerfileViewer } from "~/features/custom-images/components/DockerfileViewer";
import type { RevisionEditor } from "~/features/custom-images/components/RevisionEditor";
import { SpecSummary } from "~/features/custom-images/components/SpecSummary";

const loadRevisionEditor: LazyPanelLoader<ComponentProps<typeof RevisionEditor>> = () =>
  import("~/features/custom-images/components/RevisionEditor").then((m) => ({
    default: m.RevisionEditor,
  }));

type SpecTabProps = { tenant: string; image: CustomImage; canManage: boolean };

export function SpecTab({ tenant, image, canManage }: SpecTabProps) {
  const { t } = useTranslation("customImages");
  const revisions = useQuery(revisionsQuery(tenant, image.id));
  const [editing, setEditing] = useState(false);
  if (revisions.isPending) return <Skeleton className="h-64" />;
  if (revisions.isError)
    return <ErrorAlert error={revisions.error} onRetry={() => void revisions.refetch()} />;
  const latest = revisions.data.items.reduce<(typeof revisions.data.items)[number] | undefined>(
    (best, r) => (!best || r.revision > best.revision ? r : best),
    undefined,
  );
  if (editing) {
    return (
      <LazyPanelBoundary
        load={loadRevisionEditor}
        namespaces={["customImages", "common"]}
        componentProps={{
          tenant,
          image,
          initialSpec: latest?.spec,
          onDone: () => setEditing(false),
        }}
        fallback={<Skeleton className="h-96 w-full" />}
      />
    );
  }
  return (
    <div className="grid gap-6 xl:grid-cols-[minmax(0,1fr)_minmax(0,32rem)]">
      <Card>
        <CardHeader>
          <CardTitle className="flex items-center gap-2">
            {latest ? t("revisionTitle", { n: latest.revision }) : t("specTitle")}
            {latest ? <StatusBadge kind="imageRevision" status={latest.approval_status} /> : null}
          </CardTitle>
          {canManage ? (
            <CardAction>
              <Button size="sm" variant="outline" onClick={() => setEditing(true)}>
                <PencilIcon data-icon="inline-start" />
                {t("editSpec")}
              </Button>
            </CardAction>
          ) : null}
        </CardHeader>
        <CardContent>{latest ? <SpecSummary spec={latest.spec} /> : null}</CardContent>
      </Card>
      <Card>
        <CardHeader>
          <CardTitle>{t("preview.dockerfile")}</CardTitle>
          {latest?.dockerfile ? (
            <CardAction>
              <CopyButton
                value={latest.dockerfile}
                label={t("preview.dockerfile")}
                showLabel
                variant="outline"
                size="xs"
              />
            </CardAction>
          ) : null}
        </CardHeader>
        <CardContent>
          <DockerfileViewer
            dockerfile={latest?.dockerfile ?? ""}
            ariaLabel={t("preview.dockerfile")}
            className="max-h-[32rem]"
            viewportHeight={512}
          />
          {latest ? (
            <div className="mt-2 flex items-center gap-1.5">
              <p className="font-mono text-xs break-all text-muted-foreground">
                {latest.spec_hash}
              </p>
              <CopyButton value={latest.spec_hash} label="spec_hash" />
            </div>
          ) : null}
        </CardContent>
      </Card>
    </div>
  );
}
