import { useTranslation } from "react-i18next";

import { Input } from "~/components/ui/input";
import { Label } from "~/components/ui/label";
import { ToggleGroup, ToggleGroupItem } from "~/components/ui/toggle-group";
import type { Protocol, UpstreamCloudConfig } from "~/features/model-gateway/api";
import {
  computeBedrockSyncedUrls,
  computeVertexSyncedUrls,
} from "~/features/model-gateway/components/providerEditorHelpers";
import type { DraftUrls } from "~/features/model-gateway/providerDraft";

const AWS_REGION_PRESETS = [
  "us-east-1",
  "us-west-2",
  "eu-west-1",
  "eu-central-1",
  "ap-northeast-1",
  "ap-southeast-1",
] as const;

const GCP_LOCATION_PRESETS = [
  "global",
  "us",
  "eu",
  "us-east5",
  "us-central1",
  "europe-west4",
  "asia-northeast1",
] as const;

const AZURE_API_VERSION_PRESETS = [
  "2025-04-01-preview",
  "2025-03-01-preview",
  "2024-12-01-preview",
  "2024-10-21",
  "2024-06-01",
] as const;

export function ProviderCloudConfigSection({
  effectiveCloudProvider,
  editing,
  upstreamConfig,
  onUpstreamConfigChange,
  currentDraftUrls,
  onApplySyncedUrls,
  onBaseApiChange,
}: {
  effectiveCloudProvider: string | undefined;
  editing: boolean;
  upstreamConfig: UpstreamCloudConfig;
  onUpstreamConfigChange: (next: UpstreamCloudConfig) => void;
  currentDraftUrls: () => DraftUrls;
  onApplySyncedUrls: (urls: DraftUrls) => void;
  onBaseApiChange: (proto: Protocol) => void;
}) {
  const { t } = useTranslation(["modelGateway"]);

  const syncBedrock = (
    region: string,
    apiMode: "invoke_model" | "converse" | "mantle",
    modeChanged: boolean,
  ) => {
    const synced = computeBedrockSyncedUrls({
      editing,
      urls: currentDraftUrls(),
      region,
      apiMode,
      modeChanged,
    });
    if (!synced) return;
    onApplySyncedUrls(synced.urls);
    if (synced.baseApi) onBaseApiChange(synced.baseApi);
  };

  const syncVertex = (
    location: string,
    authMode: "service_account" | "api_key",
    authModeChanged: boolean,
  ) => {
    const synced = computeVertexSyncedUrls({
      editing,
      urls: currentDraftUrls(),
      location,
      authMode,
      authModeChanged,
    });
    if (!synced) return;
    onApplySyncedUrls(synced.urls);
    if (synced.baseApi) onBaseApiChange(synced.baseApi);
  };

  const isVertexExpress = upstreamConfig.gcp_auth_mode === "api_key";

  return (
    <div
      role="group"
      aria-label={t("modelGateway:cloudConfig.heading")}
      className="flex flex-col gap-3 rounded-lg border bg-muted/20 p-3.5"
    >
      {effectiveCloudProvider === "bedrock" ? (
        <div className="flex flex-col gap-3">
          <div className="grid gap-3 sm:grid-cols-2">
            <div className="flex flex-col gap-1.5">
              <Label htmlFor="mgw-cloud-aws-region" className="text-xs">
                {t("modelGateway:cloudConfig.awsRegion")}
              </Label>
              <Input
                id="mgw-cloud-aws-region"
                list="mgw-aws-regions"
                className="font-mono text-xs"
                placeholder={t("modelGateway:cloudConfig.awsRegionPlaceholder")}
                value={upstreamConfig.aws_region ?? ""}
                onChange={(e) => {
                  const region = e.target.value.trim();
                  const apiMode = upstreamConfig.aws_api_mode || "invoke_model";
                  onUpstreamConfigChange({ ...upstreamConfig, aws_region: region });
                  syncBedrock(region, apiMode, false);
                }}
              />
              <datalist id="mgw-aws-regions">
                {AWS_REGION_PRESETS.map((r) => (
                  <option key={r} value={r} />
                ))}
              </datalist>
            </div>
            <div className="flex flex-col gap-1.5">
              <Label className="text-xs">{t("modelGateway:cloudConfig.awsAuthMode")}</Label>
              <ToggleGroup
                value={[upstreamConfig.aws_auth_mode || "sigv4"]}
                onValueChange={(vals) => {
                  const next = vals[0] as "sigv4" | "bearer" | undefined;
                  if (next) onUpstreamConfigChange({ ...upstreamConfig, aws_auth_mode: next });
                }}
                variant="outline"
                size="sm"
                spacing={1}
              >
                <ToggleGroupItem value="sigv4">
                  {t("modelGateway:cloudConfig.awsAuthSigv4")}
                </ToggleGroupItem>
                <ToggleGroupItem value="bearer">
                  {t("modelGateway:cloudConfig.awsAuthBearer")}
                </ToggleGroupItem>
              </ToggleGroup>
            </div>
          </div>
          <div className="flex flex-col gap-1.5">
            <Label className="text-xs">{t("modelGateway:cloudConfig.awsApiMode")}</Label>
            <ToggleGroup
              value={[upstreamConfig.aws_api_mode || "invoke_model"]}
              onValueChange={(vals) => {
                const next = vals[0] as "invoke_model" | "converse" | "mantle" | undefined;
                if (!next) return;
                onUpstreamConfigChange({ ...upstreamConfig, aws_api_mode: next });
                syncBedrock(upstreamConfig.aws_region?.trim() || "us-east-1", next, true);
              }}
              variant="outline"
              size="sm"
              spacing={1}
              className="flex-wrap"
            >
              <ToggleGroupItem value="invoke_model">
                {t("modelGateway:cloudConfig.awsApiInvokeModel")}
              </ToggleGroupItem>
              <ToggleGroupItem value="converse">
                {t("modelGateway:cloudConfig.awsApiConverse")}
              </ToggleGroupItem>
              <ToggleGroupItem value="mantle">
                {t("modelGateway:cloudConfig.awsApiMantle")}
              </ToggleGroupItem>
            </ToggleGroup>
          </div>
        </div>
      ) : null}
      {effectiveCloudProvider === "vertex" ? (
        <div className="flex flex-col gap-3">
          <div className="flex flex-col gap-1.5">
            <Label className="text-xs">{t("modelGateway:cloudConfig.gcpAuthMode")}</Label>
            <ToggleGroup
              value={[upstreamConfig.gcp_auth_mode || "service_account"]}
              onValueChange={(vals) => {
                const next = vals[0] as "service_account" | "api_key" | undefined;
                if (!next) return;
                onUpstreamConfigChange({
                  ...upstreamConfig,
                  gcp_auth_mode: next,
                  ...(next === "api_key"
                    ? {
                        gcp_publisher: "google" as const,
                        ...(!upstreamConfig.gcp_location ? { gcp_location: "global" } : {}),
                      }
                    : {}),
                });
                syncVertex(upstreamConfig.gcp_location || "global", next, true);
              }}
              variant="outline"
              size="sm"
              spacing={1}
              className="flex-wrap"
            >
              <ToggleGroupItem value="service_account">
                {t("modelGateway:cloudConfig.gcpAuthServiceAccount")}
              </ToggleGroupItem>
              <ToggleGroupItem value="api_key">
                {t("modelGateway:cloudConfig.gcpAuthApiKey")}
              </ToggleGroupItem>
            </ToggleGroup>
          </div>
          <div className="grid gap-3 sm:grid-cols-2">
            <div className="flex flex-col gap-1.5">
              <Label htmlFor="mgw-cloud-gcp-project" className="text-xs">
                {t("modelGateway:cloudConfig.gcpProjectId")}
              </Label>
              <Input
                id="mgw-cloud-gcp-project"
                className="font-mono text-xs"
                placeholder={
                  isVertexExpress
                    ? t("modelGateway:cloudConfig.gcpProjectIdOptionalPlaceholder")
                    : t("modelGateway:cloudConfig.gcpProjectIdPlaceholder")
                }
                value={upstreamConfig.gcp_project_id ?? ""}
                onChange={(e) =>
                  onUpstreamConfigChange({
                    ...upstreamConfig,
                    gcp_project_id: e.target.value.trim(),
                  })
                }
              />
            </div>
            <div className="flex flex-col gap-1.5">
              <Label htmlFor="mgw-cloud-gcp-location" className="text-xs">
                {t("modelGateway:cloudConfig.gcpLocation")}
              </Label>
              <Input
                id="mgw-cloud-gcp-location"
                list="mgw-gcp-locations"
                className="font-mono text-xs"
                placeholder={t("modelGateway:cloudConfig.gcpLocationPlaceholder")}
                value={upstreamConfig.gcp_location ?? ""}
                onChange={(e) => {
                  const loc = e.target.value.trim();
                  onUpstreamConfigChange({ ...upstreamConfig, gcp_location: loc });
                  syncVertex(loc, upstreamConfig.gcp_auth_mode || "service_account", false);
                }}
              />
              <datalist id="mgw-gcp-locations">
                {GCP_LOCATION_PRESETS.map((loc) => (
                  <option key={loc} value={loc} />
                ))}
              </datalist>
            </div>
          </div>
          <div className="flex flex-col gap-1.5">
            <Label className="text-xs">{t("modelGateway:cloudConfig.gcpPublisher")}</Label>
            {isVertexExpress ? (
              <p className="text-xs text-muted-foreground" data-testid="vertex-express-google-only">
                {t("modelGateway:cloudConfig.gcpExpressGoogleOnly")}
              </p>
            ) : (
              <ToggleGroup
                value={[upstreamConfig.gcp_publisher || "google"]}
                onValueChange={(vals) => {
                  const next = vals[0] as "anthropic" | "google" | "openai" | undefined;
                  if (next) onUpstreamConfigChange({ ...upstreamConfig, gcp_publisher: next });
                }}
                variant="outline"
                size="sm"
                spacing={1}
                className="flex-wrap"
              >
                <ToggleGroupItem value="google">
                  {t("modelGateway:cloudConfig.gcpPublisherGoogle")}
                </ToggleGroupItem>
                <ToggleGroupItem value="anthropic">
                  {t("modelGateway:cloudConfig.gcpPublisherAnthropic")}
                </ToggleGroupItem>
                <ToggleGroupItem value="openai">
                  {t("modelGateway:cloudConfig.gcpPublisherOpenai")}
                </ToggleGroupItem>
              </ToggleGroup>
            )}
          </div>
        </div>
      ) : null}
      {effectiveCloudProvider === "azure" ? (
        <div className="grid gap-3 sm:grid-cols-2">
          <div className="flex flex-col gap-1.5">
            <Label htmlFor="mgw-cloud-azure-ver" className="text-xs">
              {t("modelGateway:cloudConfig.azureApiVersion")}
            </Label>
            <Input
              id="mgw-cloud-azure-ver"
              list="mgw-azure-versions"
              className="font-mono text-xs"
              placeholder={t("modelGateway:cloudConfig.azureApiVersionPlaceholder")}
              value={upstreamConfig.azure_api_version ?? ""}
              onChange={(e) =>
                onUpstreamConfigChange({
                  ...upstreamConfig,
                  azure_api_version: e.target.value.trim(),
                })
              }
            />
            <datalist id="mgw-azure-versions">
              {AZURE_API_VERSION_PRESETS.map((ver) => (
                <option key={ver} value={ver} />
              ))}
            </datalist>
          </div>
          <div className="flex flex-col gap-1.5">
            <Label htmlFor="mgw-cloud-azure-deploy" className="text-xs">
              {t("modelGateway:cloudConfig.azureDeployment")}
            </Label>
            <Input
              id="mgw-cloud-azure-deploy"
              className="font-mono text-xs"
              placeholder={t("modelGateway:cloudConfig.azureDeploymentPlaceholder")}
              value={upstreamConfig.azure_deployment ?? ""}
              onChange={(e) =>
                onUpstreamConfigChange({
                  ...upstreamConfig,
                  azure_deployment: e.target.value.trim(),
                })
              }
            />
          </div>
        </div>
      ) : null}
    </div>
  );
}
