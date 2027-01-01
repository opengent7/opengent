import { CircleCheckIcon, CircleMinusIcon, TriangleAlertIcon } from "~/components/icons";
import type { ReactNode } from "react";
import { useTranslation } from "react-i18next";

import { AdvancedSection } from "~/components/AdvancedSection";
import { Badge } from "~/components/ui/badge";
import type {
  PluginCapability,
  PluginCompatibility,
  PluginKey,
  PluginManifest,
} from "~/features/model-gateway/api";
import { useKnownIssueText } from "~/features/model-gateway/knownIssues";
import { cn } from "~/lib/utils";

type PluginKindBadgeProps = { kind: PluginManifest["plugin_kind"] };

export function PluginKindBadge({ kind }: PluginKindBadgeProps) {
  const { t } = useTranslation("modelGateway");
  return (
    <Badge variant={kind === "native" ? "secondary" : "outline"}>
      {t(`pluginCatalog.kinds.${kind}`)}
    </Badge>
  );
}

export function declaredCapabilities(
  manifest: PluginManifest,
  compatibility: PluginCompatibility,
): PluginCapability[] {
  const declared = [...new Set([...manifest.capabilities, ...manifest.optional_capabilities])];
  return declared.map((capability) =>
    compatibility.verified_capabilities.includes(capability)
      ? { capability, status: "supported" }
      : { capability, status: "unsupported", reason: "not_verified" },
  );
}

type PluginDetailsProps = {
  pluginKey: PluginKey;
  manifest: PluginManifest;
  compatibility: PluginCompatibility;
  capabilities: PluginCapability[];
  compact?: boolean;
};

export function PluginDetails({
  pluginKey,
  manifest,
  compatibility,
  capabilities,
  compact = false,
}: PluginDetailsProps) {
  const { t, i18n } = useTranslation("modelGateway");
  const sep = t("listSeparator");
  const source = compatibility.source;
  const issueText = useKnownIssueText(pluginKey);
  const capabilityLabel = (capability: string) =>
    i18n.exists(`modelGateway:external.capabilities.${capability}`)
      ? t(`external.capabilities.${capability}` as never)
      : capability;
  const technicalRows = (
    <>
      <Row label={t("pluginCatalog.fields.contract")}>
        <span className="font-mono">{manifest.contract_version}</span>
      </Row>
      <Row label={t("pluginCatalog.fields.digest")}>
        <span className="flex flex-col gap-0.5">
          <span className="font-mono text-xs break-all" data-testid={`plugin-digest-${pluginKey}`}>
            {manifest.sha256}
          </span>
          <span className="text-xs text-muted-foreground">{t("pluginCatalog.digestHelp")}</span>
        </span>
      </Row>
      <Row label={t("pluginCatalog.fields.source")}>
        <span className="font-mono text-xs break-all">
          {[source.fork ?? source.upstream, source.commit ? `@${source.commit.slice(0, 12)}` : ""]
            .filter(Boolean)
            .join("")}
          {` (${source.license})`}
        </span>
      </Row>
      <Row label={t("pluginCatalog.fields.verifiedAt")}>
        <span className="tabular-nums">{compatibility.verified_at}</span>
      </Row>
    </>
  );
  return (
    <div className="flex flex-col gap-4">
      <dl className="grid grid-cols-1 gap-x-6 gap-y-3 text-sm sm:grid-cols-[10rem_1fr]">
        <Row label={t("pluginCatalog.fields.version")}>
          <span className="font-mono break-all">{manifest.version}</span>
        </Row>
        {!compact ? technicalRows : null}
        <Row label={t("pluginCatalog.fields.protocols")}>
          {manifest.supported_protocols.map((p) => t(`protocols.${p}`)).join(sep)}
        </Row>
        <Row label={t("pluginCatalog.fields.credentials")}>
          <span>
            {manifest.credential_purposes
              .map((p) =>
                i18n.exists(`modelGateway:pluginCatalog.credentialPurposes.${p}`)
                  ? t(`pluginCatalog.credentialPurposes.${p}` as never)
                  : p,
              )
              .join(sep)}
          </span>
        </Row>
        <Row label={t("pluginCatalog.fields.lockedVersions")}>
          {compatibility.locked_versions.length === 0 ? (
            <span className="text-muted-foreground">{t("pluginCatalog.noLockedVersions")}</span>
          ) : (
            <span className="flex flex-col gap-0.5">
              {compatibility.locked_versions.map((v) => (
                <span key={v.version} className="flex flex-col">
                  <span className="font-mono">{v.version}</span>
                  {v.image ? (
                    <span className="font-mono text-xs break-all text-muted-foreground">
                      {v.image}
                    </span>
                  ) : null}
                </span>
              ))}
              <span className="text-xs text-muted-foreground">
                {t("pluginCatalog.otherVersions")}
              </span>
            </span>
          )}
        </Row>
        <Row label={t("pluginCatalog.fields.capabilities")}>
          <ul
            className="flex flex-wrap gap-1.5"
            aria-label={t("pluginCatalog.fields.capabilities")}
          >
            {capabilities.map((c) => {
              const ok = c.status === "supported";
              const capName = capabilityLabel(c.capability);
              const label = ok
                ? t("pluginCatalog.capability.supported")
                : c.reason
                  ? t("pluginCatalog.capability.unsupportedWithReason", {
                      reason: t(`pluginCatalog.capability.reasons.${c.reason}`),
                    })
                  : t("pluginCatalog.capability.unsupported");
              return (
                <li key={c.capability}>
                  <Badge
                    variant="outline"
                    className={cn(!ok && "text-muted-foreground line-through decoration-1")}
                    title={`${capName}: ${label}`}
                    aria-label={`${c.capability}: ${label}`}
                    data-capability={c.capability}
                    data-status={c.status}
                  >
                    {ok ? (
                      <CircleCheckIcon
                        data-icon="inline-start"
                        className="text-success-foreground"
                      />
                    ) : (
                      <CircleMinusIcon data-icon="inline-start" />
                    )}
                    <span className={capName === c.capability ? "font-mono" : undefined}>
                      {capName}
                    </span>
                  </Badge>
                </li>
              );
            })}
          </ul>
          {capabilities.some((c) => c.status === "unsupported") ? (
            <ul className="mt-1.5 flex flex-col gap-0.5 text-xs text-muted-foreground">
              {[
                ...new Set(capabilities.filter((c) => c.reason).map((c) => c.reason as string)),
              ].map((reason) => (
                <li key={reason}>
                  {t("pluginCatalog.capability.unsupportedList", {
                    reason: t(`pluginCatalog.capability.reasons.${reason}` as never),
                    list: capabilities
                      .filter((c) => c.reason === reason)
                      .map((c) => (compact ? capabilityLabel(c.capability) : c.capability))
                      .join(sep),
                  })}
                </li>
              ))}
            </ul>
          ) : null}
        </Row>
        <Row label={t("pluginCatalog.fields.knownIssues")}>
          {compatibility.known_issues.length === 0 ? (
            <span className="text-muted-foreground">{t("pluginCatalog.noKnownIssues")}</span>
          ) : (
            <ul className="flex flex-col gap-1">
              {compatibility.known_issues.map((k) => (
                <li key={k.code} className="flex items-start gap-1.5">
                  <TriangleAlertIcon
                    className="mt-0.5 size-3.5 shrink-0 text-warning-foreground"
                    aria-hidden
                  />
                  <span className="min-w-0 break-words">{issueText(k.code, k.summary)}</span>
                </li>
              ))}
            </ul>
          )}
        </Row>
      </dl>
      {compact ? (
        <AdvancedSection title={t("pluginCatalog.technicalDetails")}>
          <dl className="grid grid-cols-1 gap-x-6 gap-y-3 text-sm sm:grid-cols-[10rem_1fr]">
            {technicalRows}
          </dl>
        </AdvancedSection>
      ) : null}
    </div>
  );
}

function Row({ label, children }: { label: string; children: ReactNode }) {
  return (
    <>
      <dt className="text-muted-foreground">{label}</dt>
      <dd className="min-w-0">{children}</dd>
    </>
  );
}
