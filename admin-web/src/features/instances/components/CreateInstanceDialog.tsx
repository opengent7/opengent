import type { components } from "@opengent/sdk";
import { useQuery, useQueryClient } from "@tanstack/react-query";
import { useNavigate } from "@tanstack/react-router";
import {
  CheckIcon,
  ChevronDownIcon,
  ChevronLeftIcon,
  ChevronRightIcon,
  CodeIcon,
  ContainerIcon,
  CpuIcon,
  InfoIcon,
  LayersIcon,
  SearchIcon,
  ServerIcon,
  ShuffleIcon,
  XIcon,
} from "~/components/icons";
import {
  memo,
  type ReactNode,
  useDeferredValue,
  useId,
  useState,
  useSyncExternalStore,
} from "react";
import { useTranslation } from "react-i18next";

import { api } from "~/api/client";
import { isApiError } from "~/api/errors";
import { AdvancedSection } from "~/components/AdvancedSection";
import { CopyButton } from "~/components/CopyButton";
import { ErrorAlert } from "~/components/ErrorAlert";
import { HelpTip } from "~/components/HelpTip";
import { PageHeader } from "~/components/PageHeader";
import { StepBadge } from "~/components/StepBadge";
import { Alert, AlertDescription } from "~/components/ui/alert";
import { Badge } from "~/components/ui/badge";
import { Button } from "~/components/ui/button";
import {
  Card,
  CardAction,
  CardContent,
  CardDescription,
  CardHeader,
  CardTitle,
} from "~/components/ui/card";
import { Field, FieldDescription, FieldError, FieldGroup, FieldLabel } from "~/components/ui/field";
import { Input } from "~/components/ui/input";
import {
  InputGroup,
  InputGroupAddon,
  InputGroupButton,
  InputGroupInput,
} from "~/components/ui/input-group";
import { RadioCardGroup, RadioCardItem } from "~/components/ui/radio-card-group";
import { Spinner } from "~/components/ui/spinner";
import { Switch } from "~/components/ui/switch";
import { ToggleGroup, ToggleGroupItem } from "~/components/ui/toggle-group";
import { instanceClassesQuery } from "~/features/config/api";
import { OptionSelect } from "~/features/config/components/OptionSelect";
import { projectImagesQuery } from "~/features/custom-images/api";
import { isHibernateColdStart } from "~/features/instances/actions";
import { instanceRuntimesQuery } from "~/features/instances/api";
import {
  type CreateCompatibility,
  evaluateCreateCompatibility,
  targetSandboxConfig,
  targetSupportsCustomImage,
} from "~/features/instances/compatibility";
import { STANDARD_IMAGE_VALUE } from "~/features/instances/constants";
import { formatResources } from "~/features/instances/format";
import {
  buildCreateInstanceSnippets,
  generateWorkspaceName,
} from "~/features/instances/nameGenerator";
import { invalidateInstanceViews } from "~/features/instances/useInstanceAction";
import { normalizeTarget, sandboxDriversQuery, targetsQuery } from "~/features/machines/api";
import { tenantProjectsQuery } from "~/features/tenants/api";
import { useApiMutation } from "~/hooks/useApiMutation";

export { STANDARD_IMAGE_VALUE };

type Target = components["schemas"]["Target"];
type InstanceClass = components["schemas"]["InstanceClass"];
type SandboxDriver = components["schemas"]["SandboxDriver"];
type DependencyQueryLike = {
  isPending: boolean;
  isError: boolean;
  error: unknown;
  refetch: () => Promise<unknown>;
};

const DEFAULT_VALUE = "__default__";
const TEMPLATE_PREVIEW_LIMIT = 6;
const TEMPLATE_BATCH_SIZE = 24;
const CLASS_PREVIEW_LIMIT = 6;
const CLASS_BATCH_SIZE = 24;
const TARGET_PREVIEW_LIMIT = 6;
const TARGET_BATCH_SIZE = 24;
const EMPTY_DRIVERS: readonly SandboxDriver[] = [];
const EMPTY_CLASSES: readonly InstanceClass[] = [];

type NameStore = {
  get: () => string;
  set: (next: string) => void;
  subscribe: (listener: () => void) => () => void;
};

function createNameStore(initial: string): NameStore {
  let value = initial;
  const listeners = new Set<() => void>();
  return {
    get: () => value,
    set: (next: string) => {
      if (Object.is(value, next)) return;
      value = next;
      for (const listener of listeners) listener();
    },
    subscribe: (listener: () => void) => {
      listeners.add(listener);
      return () => {
        listeners.delete(listener);
      };
    },
  };
}

function buildDriverNameMap(drivers?: readonly SandboxDriver[]): Map<string, string> {
  const map = new Map<string, string>();
  if (!drivers) return map;
  for (const d of drivers) {
    const trimmed = d.display_name?.trim();
    if (trimmed) map.set(d.driver, trimmed);
  }
  return map;
}

function selectNormalizedTargets<T extends { items: Target[] }>(data: T) {
  return { ...data, items: data.items.map(normalizeTarget) };
}

function sandboxDriversKey(drivers: readonly SandboxDriver[]): string {
  if (drivers.length === 0) return "";
  const parts: string[] = [];
  for (const d of drivers) {
    parts.push(`${d.driver}\0${d.display_name ?? ""}`);
  }
  return parts.join("\x1f");
}

type IndexedTargetOption = { target: Target; haystack: string };
type TargetIndexCacheEntry = {
  lang: string;
  driversKey: string;
  entries: IndexedTargetOption[];
};

const targetCardIndexCache = new WeakMap<readonly Target[], TargetIndexCacheEntry>();

function getIndexedTargetOptions(
  targets: readonly Target[],
  driversKey: string,
  lang: string,
  metaLabel: (target: Target) => string,
): IndexedTargetOption[] {
  const cached = targetCardIndexCache.get(targets);
  if (cached && cached.lang === lang && cached.driversKey === driversKey) {
    return cached.entries;
  }
  const entries = targets.map((target) => ({
    target,
    haystack: [
      target.name,
      target.id,
      target.type,
      targetSandboxConfig(target)?.driver,
      metaLabel(target),
    ]
      .filter(Boolean)
      .join(" ")
      .toLowerCase(),
  }));
  targetCardIndexCache.set(targets, { lang, driversKey, entries });
  return entries;
}

type CreateInstanceWorkspaceProps = {
  tenant: string;
  tenantId?: string;
  initialProject?: string;
  initialTemplate?: string;
  onCancel: () => void;
};

export function CreateInstanceWorkspace(props: CreateInstanceWorkspaceProps) {
  return (
    <CreateInstanceForm
      key={JSON.stringify([
        props.tenant,
        props.tenantId,
        props.initialProject,
        props.initialTemplate,
      ])}
      {...props}
    />
  );
}

function DependencyStatus({
  query,
  label,
  empty,
}: {
  query: DependencyQueryLike;
  label: string;
  empty: boolean;
}) {
  const { t } = useTranslation(["instances", "common"]);
  if (query.isPending)
    return (
      <FieldDescription role="status">
        {label} {t("common:status.loading")}
      </FieldDescription>
    );
  if (query.isError) {
    const denied =
      isApiError(query.error, "PERMISSION_DENIED") ||
      (isApiError(query.error) && query.error.status === 403);
    return (
      <ErrorAlert
        error={query.error}
        title={label}
        onRetry={denied ? undefined : () => void query.refetch()}
      />
    );
  }
  return empty ? (
    <FieldDescription>{t("instances:create.emptyDependency", { label })}</FieldDescription>
  ) : null;
}

function SelectionUnavailableAlert({
  resetLabel,
  onReset,
}: {
  resetLabel: string;
  onReset: () => void;
}) {
  const { t } = useTranslation("instances");
  return (
    <div role="alert" className="flex flex-col items-start gap-2">
      <FieldError>{t("create.selectionUnavailable")}</FieldError>
      <Button type="button" size="sm" variant="outline" onClick={onReset}>
        {resetLabel}
      </Button>
    </div>
  );
}

const InstanceNameField = memo(function InstanceNameField({
  nameStore,
  disabled,
}: {
  nameStore: NameStore;
  disabled: boolean;
}) {
  const { t } = useTranslation("instances");
  const nameInputId = useId();
  const name = useSyncExternalStore(nameStore.subscribe, nameStore.get, nameStore.get);
  const trimmedName = name.trim();
  const nameValid = trimmedName.length >= 1 && trimmedName.length <= 100;

  return (
    <Field data-invalid={name.length > 0 && !nameValid}>
      <div className="flex items-center gap-1.5">
        <FieldLabel htmlFor={nameInputId}>{t("fields.name")}</FieldLabel>
        <HelpTip content={t("create.nameHelp")} />
      </div>
      <div className="flex items-center gap-2">
        <Input
          id={nameInputId}
          maxLength={100}
          placeholder={t("create.namePlaceholder")}
          disabled={disabled}
          value={name}
          onChange={(e) => nameStore.set(e.target.value)}
        />
        <Button
          type="button"
          variant="outline"
          size="icon"
          aria-label={t("create.shuffleName")}
          title={t("create.shuffleName")}
          disabled={disabled}
          onClick={() => nameStore.set(generateWorkspaceName())}
        >
          <ShuffleIcon className="size-4" />
        </Button>
      </div>
      {name.length > 0 && !nameValid ? (
        <FieldError>{t("actions.rename.nameInvalid")}</FieldError>
      ) : null}
    </Field>
  );
});

type TemplateCardOption = {
  value: string;
  title: string;
  subtitle: string;
  kind: "default" | "standard" | "custom";
};

const TemplateSelectorCard = memo(function TemplateSelectorCard({
  step,
  projectId,
  projectImagesQuery: projectImages,
  availableImages,
  showImagePicker,
  canChooseStandard,
  imageChoice,
  selectedImageUnavailable,
  compatibility,
  disabled,
  onSelectImage,
}: {
  step: number;
  projectId: string;
  projectImagesQuery: DependencyQueryLike & { isSuccess: boolean };
  availableImages: readonly { id: string; key: string; name: string }[];
  showImagePicker: boolean;
  canChooseStandard: boolean;
  imageChoice: string;
  selectedImageUnavailable: boolean;
  compatibility: CreateCompatibility;
  disabled: boolean;
  onSelectImage: (next: string) => void;
}) {
  const { t } = useTranslation(["instances", "common"]);
  const [templateSearch, setTemplateSearch] = useState("");
  const deferredTemplateSearch = useDeferredValue(templateSearch);
  const [extraTemplates, setExtraTemplates] = useState(0);
  const [prevProjectId, setPrevProjectId] = useState(projectId);
  const [prevTemplateScopeKey, setPrevTemplateScopeKey] = useState("");

  if (prevProjectId !== projectId) {
    setPrevProjectId(projectId);
    if (templateSearch !== "") setTemplateSearch("");
    if (extraTemplates !== 0) setExtraTemplates(0);
  }

  const allTemplateCards: TemplateCardOption[] = [
    {
      value: DEFAULT_VALUE,
      title: t("instances:create.imageDefault"),
      subtitle: t("instances:create.templateDefaultDesc"),
      kind: "default",
    },
    ...(canChooseStandard
      ? [
          {
            value: STANDARD_IMAGE_VALUE,
            title: t("instances:create.imageStandard"),
            subtitle: t("instances:create.templateStandardDesc"),
            kind: "standard" as const,
          },
        ]
      : []),
    ...availableImages.map((img) => ({
      value: img.id,
      title: img.name,
      subtitle: img.key,
      kind: "custom" as const,
    })),
  ];

  const normalizedQuery = deferredTemplateSearch.trim().toLowerCase();
  const urgentTemplateQuery = templateSearch.trim().toLowerCase();
  const filteredTemplateCards = normalizedQuery
    ? allTemplateCards.filter(
        (card) =>
          card.title.toLowerCase().includes(normalizedQuery) ||
          card.subtitle.toLowerCase().includes(normalizedQuery),
      )
    : allTemplateCards;
  const templateScopeKey = `${projectId}\0${urgentTemplateQuery}`;
  if (prevTemplateScopeKey !== templateScopeKey) {
    setPrevTemplateScopeKey(templateScopeKey);
    if (extraTemplates !== 0) {
      setExtraTemplates(0);
    }
  }
  const baseTemplateLimit = normalizedQuery ? TEMPLATE_BATCH_SIZE : TEMPLATE_PREVIEW_LIMIT;
  const effectiveExtraTemplates = prevTemplateScopeKey === templateScopeKey ? extraTemplates : 0;
  const templateCap = baseTemplateLimit + effectiveExtraTemplates;
  const slicedTemplateCards = filteredTemplateCards.slice(0, templateCap);
  const selectedTemplateCard =
    imageChoice && !slicedTemplateCards.some((card) => card.value === imageChoice)
      ? filteredTemplateCards.find((card) => card.value === imageChoice)
      : undefined;
  const cappedTemplateCards = selectedTemplateCard
    ? [...slicedTemplateCards, selectedTemplateCard]
    : slicedTemplateCards;
  const hiddenTemplateCount = filteredTemplateCards.length - cappedTemplateCards.length;

  return (
    <Card>
      <CardHeader>
        <div className="flex items-center gap-2.5">
          <StepBadge step={step} />
          <CardTitle>{t("instances:create.stepTemplateTitle")}</CardTitle>
        </div>
        <CardDescription>{t("instances:create.stepTemplateDescription")}</CardDescription>
      </CardHeader>
      <CardContent className="flex flex-col gap-4">
        {projectId ? (
          <DependencyStatus
            query={projectImages}
            label={t("instances:create.runtimeLabel")}
            empty={false}
          />
        ) : null}
        {showImagePicker && projectImages.isSuccess ? (
          <>
            {allTemplateCards.length > 4 || Boolean(templateSearch) ? (
              <InputGroup className="max-w-sm">
                <InputGroupInput
                  placeholder={t("instances:create.searchTemplates")}
                  aria-label={t("instances:create.searchTemplates")}
                  value={templateSearch}
                  onChange={(e) => setTemplateSearch(e.target.value)}
                />
                <InputGroupAddon>
                  <SearchIcon />
                </InputGroupAddon>
                {templateSearch ? (
                  <InputGroupAddon align="inline-end">
                    <InputGroupButton
                      size="icon-xs"
                      aria-label={t("common:actions.clear")}
                      onClick={() => setTemplateSearch("")}
                    >
                      <XIcon />
                    </InputGroupButton>
                  </InputGroupAddon>
                ) : null}
              </InputGroup>
            ) : null}
            {cappedTemplateCards.length === 0 ? (
              <div className="flex items-center justify-between gap-3 rounded-lg border border-dashed p-4">
                <FieldDescription>
                  {t("instances:create.emptyDependency", {
                    label: t("instances:create.runtimeLabel"),
                  })}
                </FieldDescription>
                {templateSearch ? (
                  <Button
                    type="button"
                    variant="outline"
                    size="sm"
                    onClick={() => setTemplateSearch("")}
                  >
                    {t("common:actions.clear")}
                  </Button>
                ) : null}
              </div>
            ) : (
              <RadioCardGroup
                aria-label={t("instances:create.runtimeLabel")}
                value={imageChoice}
                disabled={disabled}
                onValueChange={onSelectImage}
                className="sm:grid-cols-2 lg:grid-cols-3"
              >
                {cappedTemplateCards.map((card) => {
                  const selected = imageChoice === card.value;
                  const incompatible = !compatibility.imageChoiceAllowedByTarget(card.value);
                  return (
                    <RadioCardItem
                      key={card.value}
                      value={card.value}
                      disabled={disabled || (incompatible && !selected)}
                    >
                      <div className="flex w-full items-center gap-2">
                        {card.kind === "custom" ? (
                          <ContainerIcon className="size-4 shrink-0 text-muted-foreground" />
                        ) : (
                          <LayersIcon className="size-4 shrink-0 text-muted-foreground" />
                        )}
                        <span className="min-w-0 flex-1 truncate text-sm font-medium">
                          {card.title}
                        </span>
                        {selected ? (
                          <CheckIcon className="size-4 shrink-0 text-foreground" />
                        ) : null}
                      </div>
                      <span className="line-clamp-2 w-full text-xs text-muted-foreground">
                        {incompatible
                          ? t("instances:create.templateIncompatibleTarget")
                          : card.subtitle}
                      </span>
                    </RadioCardItem>
                  );
                })}
              </RadioCardGroup>
            )}
            {hiddenTemplateCount > 0 || effectiveExtraTemplates > 0 ? (
              <div className="flex flex-wrap items-center gap-2">
                {hiddenTemplateCount > 0 ? (
                  <Button
                    type="button"
                    variant="ghost"
                    size="sm"
                    className="w-fit text-muted-foreground"
                    onClick={() => setExtraTemplates((prev) => prev + TEMPLATE_BATCH_SIZE)}
                  >
                    {t("common:actions.showMore")}
                  </Button>
                ) : null}
                {effectiveExtraTemplates > 0 ? (
                  <Button
                    type="button"
                    variant="ghost"
                    size="sm"
                    className="w-fit text-muted-foreground"
                    onClick={() => setExtraTemplates(0)}
                  >
                    {t("instances:create.showFewerTemplates")}
                  </Button>
                ) : null}
                <span className="text-xs text-muted-foreground tabular-nums">
                  {t("common:table.showingOf", {
                    shown: cappedTemplateCards.length,
                    total: filteredTemplateCards.length,
                  })}
                </span>
              </div>
            ) : null}
          </>
        ) : null}
        {selectedImageUnavailable ? (
          <SelectionUnavailableAlert
            resetLabel={t("instances:create.imageDefault")}
            onReset={() => onSelectImage(DEFAULT_VALUE)}
          />
        ) : null}
      </CardContent>
    </Card>
  );
});

const ClassSelectorCard = memo(function ClassSelectorCard({
  step,
  projectId,
  classesQuery: classes,
  classItems,
  defaultClass,
  instanceClass,
  radioClassValue,
  selectedClassUnavailable,
  compatibility,
  disabled,
  onSelectClass,
}: {
  step: number;
  projectId: string;
  classesQuery: DependencyQueryLike & { isSuccess: boolean };
  classItems: readonly InstanceClass[];
  defaultClass: InstanceClass | undefined;
  instanceClass: string;
  radioClassValue: string;
  selectedClassUnavailable: boolean;
  compatibility: CreateCompatibility;
  disabled: boolean;
  onSelectClass: (next: string) => void;
}) {
  const { t } = useTranslation(["instances", "common"]);
  const [classSearch, setClassSearch] = useState("");
  const deferredClassSearch = useDeferredValue(classSearch);
  const [extraClasses, setExtraClasses] = useState(0);
  const [prevProjectId, setPrevProjectId] = useState(projectId);
  const [prevScopeKey, setPrevScopeKey] = useState("");

  if (prevProjectId !== projectId) {
    setPrevProjectId(projectId);
    if (classSearch !== "") setClassSearch("");
    if (extraClasses !== 0) setExtraClasses(0);
  }

  const hasDefaultClassCard = Boolean(defaultClass);
  const normalizedQuery = deferredClassSearch.trim().toLowerCase();
  const urgentQuery = classSearch.trim().toLowerCase();
  const scopeKey = `${projectId}\0${urgentQuery}`;
  if (prevScopeKey !== scopeKey) {
    setPrevScopeKey(scopeKey);
    if (extraClasses !== 0) setExtraClasses(0);
  }

  const defaultLabel = t("instances:create.classDefault");
  const defaultMatchesQuery =
    !hasDefaultClassCard &&
    (!normalizedQuery || defaultLabel.toLowerCase().includes(normalizedQuery));
  const showSyntheticDefault =
    !hasDefaultClassCard && (defaultMatchesQuery || instanceClass === DEFAULT_VALUE);
  const filteredClasses = normalizedQuery
    ? classItems.filter((cls) => {
        const hay = `${cls.name} ${cls.key} ${cls.sandbox_level ?? ""}`.toLowerCase();
        return hay.includes(normalizedQuery);
      })
    : classItems;
  const baseLimit = normalizedQuery ? CLASS_BATCH_SIZE : CLASS_PREVIEW_LIMIT;
  const effectiveExtra = prevScopeKey === scopeKey ? extraClasses : 0;
  const cap = baseLimit + effectiveExtra;
  const classSlotLimit = showSyntheticDefault ? Math.max(0, cap - 1) : cap;
  const slicedClasses = filteredClasses.slice(0, classSlotLimit);
  const selectedOutsideSlice =
    radioClassValue !== DEFAULT_VALUE && !slicedClasses.some((c) => c.key === radioClassValue)
      ? classItems.find((c) => c.key === radioClassValue)
      : undefined;
  const cappedClasses = selectedOutsideSlice
    ? [...slicedClasses, selectedOutsideSlice]
    : slicedClasses;
  const selectedInFiltered = Boolean(
    selectedOutsideSlice && filteredClasses.includes(selectedOutsideSlice),
  );
  const totalFilteredCount = filteredClasses.length + (defaultMatchesQuery ? 1 : 0);
  const shownMatchingCount =
    slicedClasses.length + (selectedInFiltered ? 1 : 0) + (defaultMatchesQuery ? 1 : 0);
  const shownCount = cappedClasses.length + (showSyntheticDefault ? 1 : 0);
  const hiddenCount = Math.max(0, totalFilteredCount - shownMatchingCount);
  const showSearch = classItems.length > CLASS_PREVIEW_LIMIT || Boolean(classSearch);
  const noSearchMatches = Boolean(normalizedQuery) && totalFilteredCount === 0;

  return (
    <Card>
      <CardHeader>
        <div className="flex items-center gap-2.5">
          <StepBadge step={step} />
          <CardTitle>{t("instances:create.stepSizeTitle")}</CardTitle>
        </div>
        <CardDescription>{t("instances:create.stepSizeDescription")}</CardDescription>
      </CardHeader>
      <CardContent className="flex flex-col gap-3">
        {projectId ? (
          <DependencyStatus
            query={classes}
            label={t("instances:create.classLabel")}
            empty={!classItems.length}
          />
        ) : null}
        {classes.isSuccess && classItems.length > 0 ? (
          <>
            {showSearch ? (
              <InputGroup className="max-w-sm">
                <InputGroupInput
                  placeholder={t("common:search.placeholderGeneric")}
                  aria-label={t("common:search.placeholderGeneric")}
                  value={classSearch}
                  onChange={(e) => setClassSearch(e.target.value)}
                />
                <InputGroupAddon>
                  <SearchIcon />
                </InputGroupAddon>
                {classSearch ? (
                  <InputGroupAddon align="inline-end">
                    <InputGroupButton
                      size="icon-xs"
                      aria-label={t("common:actions.clear")}
                      onClick={() => setClassSearch("")}
                    >
                      <XIcon />
                    </InputGroupButton>
                  </InputGroupAddon>
                ) : null}
              </InputGroup>
            ) : null}
            {noSearchMatches ? (
              <div className="flex items-center justify-between gap-3 rounded-lg border border-dashed p-4">
                <FieldDescription>
                  {t("instances:create.emptyDependency", {
                    label: t("instances:create.classLabel"),
                  })}
                </FieldDescription>
                {classSearch ? (
                  <Button
                    type="button"
                    variant="outline"
                    size="sm"
                    onClick={() => setClassSearch("")}
                  >
                    {t("common:actions.clear")}
                  </Button>
                ) : null}
              </div>
            ) : null}
            {shownCount > 0 ? (
              <RadioCardGroup
                aria-label={t("instances:create.classLabel")}
                value={radioClassValue}
                disabled={disabled || !projectId}
                onValueChange={(nextKey) =>
                  onSelectClass(
                    defaultClass && nextKey === defaultClass.key ? DEFAULT_VALUE : nextKey,
                  )
                }
                className="sm:grid-cols-2 lg:grid-cols-3"
              >
                {showSyntheticDefault ? (
                  <RadioCardItem
                    value={DEFAULT_VALUE}
                    disabled={
                      disabled ||
                      !projectId ||
                      (!compatibility.defaultClassAllowedByTarget &&
                        instanceClass !== DEFAULT_VALUE)
                    }
                  >
                    <div className="flex w-full items-center gap-2">
                      <CpuIcon className="size-4 shrink-0 text-muted-foreground" />
                      <span className="min-w-0 flex-1 truncate text-sm font-medium">
                        {defaultLabel}
                      </span>
                      {instanceClass === DEFAULT_VALUE ? (
                        <CheckIcon className="size-4 shrink-0 text-foreground" />
                      ) : null}
                    </div>
                    <span className="text-xs text-muted-foreground">
                      {!compatibility.defaultClassAllowedByTarget
                        ? t("instances:create.classIncompatibleTarget")
                        : t("instances:create.classDefaultDesc")}
                    </span>
                  </RadioCardItem>
                ) : null}
                {cappedClasses.map((cls) => {
                  const selected = radioClassValue === cls.key;
                  const incompatible = !compatibility.classAllowedByTarget(cls);
                  const resText = formatResources({
                    cpu_millis: cls.cpu_millis,
                    memory_bytes: cls.memory_bytes,
                    disk_bytes: cls.disk_bytes,
                  });
                  return (
                    <RadioCardItem
                      key={cls.key}
                      value={cls.key}
                      disabled={disabled || !projectId || (incompatible && !selected)}
                    >
                      <div className="flex w-full items-center gap-2">
                        <span className="min-w-0 flex-1 truncate text-sm font-medium">
                          {cls.name}
                        </span>
                        {cls.default ? (
                          <Badge variant="secondary">{t("instances:create.defaultBadge")}</Badge>
                        ) : null}
                        {cls.sandbox_level && cls.sandbox_level !== "standard" ? (
                          <Badge variant="outline">{cls.sandbox_level}</Badge>
                        ) : null}
                        {selected ? (
                          <CheckIcon className="size-4 shrink-0 text-foreground" />
                        ) : null}
                      </div>
                      <span className="text-xs text-muted-foreground tabular-nums">
                        {incompatible ? t("instances:create.classIncompatibleTarget") : resText}
                      </span>
                    </RadioCardItem>
                  );
                })}
              </RadioCardGroup>
            ) : null}
            {hiddenCount > 0 || effectiveExtra > 0 ? (
              <div className="flex flex-wrap items-center gap-2">
                {hiddenCount > 0 ? (
                  <Button
                    type="button"
                    variant="ghost"
                    size="sm"
                    className="w-fit text-muted-foreground"
                    onClick={() => setExtraClasses((prev) => prev + CLASS_BATCH_SIZE)}
                  >
                    {t("common:actions.showMore")}
                  </Button>
                ) : null}
                <span className="text-xs text-muted-foreground tabular-nums">
                  {t("common:table.showingOf", {
                    shown: shownMatchingCount,
                    total: totalFilteredCount,
                  })}
                </span>
              </div>
            ) : null}
          </>
        ) : projectId && !classes.isSuccess && !selectedClassUnavailable ? (
          <FieldDescription>{t("instances:create.classDefault")}</FieldDescription>
        ) : null}
        {selectedClassUnavailable ? (
          <SelectionUnavailableAlert
            resetLabel={defaultClass ? defaultClass.name : t("instances:create.classDefault")}
            onReset={() => onSelectClass(DEFAULT_VALUE)}
          />
        ) : null}
      </CardContent>
    </Card>
  );
});

const TargetSelectorCard = memo(function TargetSelectorCard({
  step,
  projectId,
  targetsQuery: targets,
  driversQuery: drivers,
  driverItems,
  driverNameByKey,
  readyTargets,
  hasSandboxTarget,
  targetId,
  selectedTargetUnavailable,
  coldStartTarget,
  compatibility,
  allowTargetFallbackApplicable,
  allowTargetFallback,
  disabled,
  onSelectTarget,
  onAllowTargetFallbackChange,
}: {
  step: number;
  projectId: string;
  targetsQuery: DependencyQueryLike & { isSuccess: boolean };
  driversQuery: DependencyQueryLike;
  driverItems: readonly SandboxDriver[];
  driverNameByKey: ReadonlyMap<string, string>;
  readyTargets: readonly Target[];
  hasSandboxTarget: boolean;
  targetId: string;
  selectedTargetUnavailable: boolean;
  coldStartTarget: boolean;
  compatibility: CreateCompatibility;
  allowTargetFallbackApplicable: boolean;
  allowTargetFallback: boolean;
  disabled: boolean;
  onSelectTarget: (next: string) => void;
  onAllowTargetFallbackChange: (next: boolean) => void;
}) {
  const { t, i18n } = useTranslation(["instances", "machines", "common"]);
  const fallbackSwitchId = useId();
  const [targetSearch, setTargetSearch] = useState("");
  const deferredTargetSearch = useDeferredValue(targetSearch);
  const [extraTargets, setExtraTargets] = useState(0);
  const [prevProjectId, setPrevProjectId] = useState(projectId);
  const [prevScopeKey, setPrevScopeKey] = useState("");

  if (prevProjectId !== projectId) {
    setPrevProjectId(projectId);
    if (targetSearch !== "") setTargetSearch("");
    if (extraTargets !== 0) setExtraTargets(0);
  }

  const targetMetaLabel = (target: Target) => {
    const sb = targetSandboxConfig(target);
    if (target.type === "sandbox" && sb) {
      const mapped = driverNameByKey.get(sb.driver);
      if (mapped) return mapped;
      return i18n.exists(`machines:sandbox.drivers.${sb.driver}`)
        ? t(`machines:sandbox.drivers.${sb.driver}` as never)
        : sb.driver;
    }
    return i18n.exists(`machines:types.${target.type}`)
      ? t(`machines:types.${target.type}` as never)
      : target.type;
  };

  const normalizedQuery = deferredTargetSearch.trim().toLowerCase();
  const urgentQuery = targetSearch.trim().toLowerCase();
  const scopeKey = `${projectId}\0${urgentQuery}`;
  if (prevScopeKey !== scopeKey) {
    setPrevScopeKey(scopeKey);
    if (extraTargets !== 0) setExtraTargets(0);
  }

  const autoLabel = t("instances:create.targetAuto");
  const autoMatchesQuery = !normalizedQuery || autoLabel.toLowerCase().includes(normalizedQuery);
  const showAutoCard = autoMatchesQuery || targetId === DEFAULT_VALUE;
  let filteredTargets: readonly Target[];
  if (!normalizedQuery) {
    filteredTargets = readyTargets;
  } else {
    const indexed = getIndexedTargetOptions(
      readyTargets,
      sandboxDriversKey(driverItems),
      i18n.language,
      targetMetaLabel,
    );
    const matched: Target[] = [];
    for (const entry of indexed) {
      if (entry.haystack.includes(normalizedQuery)) matched.push(entry.target);
    }
    filteredTargets = matched;
  }

  const baseLimit = normalizedQuery ? TARGET_BATCH_SIZE : TARGET_PREVIEW_LIMIT;
  const effectiveExtra = prevScopeKey === scopeKey ? extraTargets : 0;
  const cap = baseLimit + effectiveExtra;
  const targetSlotLimit = showAutoCard ? Math.max(0, cap - 1) : cap;
  const slicedTargets = filteredTargets.slice(0, targetSlotLimit);
  const selectedOutsideSlice =
    targetId !== DEFAULT_VALUE && !slicedTargets.some((x) => x.id === targetId)
      ? readyTargets.find((x) => x.id === targetId)
      : undefined;
  const cappedTargets = selectedOutsideSlice
    ? [...slicedTargets, selectedOutsideSlice]
    : slicedTargets;
  const selectedInFiltered = Boolean(
    selectedOutsideSlice && filteredTargets.includes(selectedOutsideSlice),
  );
  const totalFilteredCount = filteredTargets.length + (autoMatchesQuery ? 1 : 0);
  const shownMatchingCount =
    slicedTargets.length + (selectedInFiltered ? 1 : 0) + (autoMatchesQuery ? 1 : 0);
  const shownCount = cappedTargets.length + (showAutoCard ? 1 : 0);
  const hiddenCount = Math.max(0, totalFilteredCount - shownMatchingCount);
  const showSearch = readyTargets.length + 1 > TARGET_PREVIEW_LIMIT || Boolean(targetSearch);
  const noSearchMatches = Boolean(normalizedQuery) && totalFilteredCount === 0;

  return (
    <Card>
      <CardHeader>
        <div className="flex items-center gap-2.5">
          <StepBadge step={step} />
          <CardTitle>{t("instances:create.stepPlacementTitle")}</CardTitle>
        </div>
        <CardDescription>{t("instances:create.stepPlacementDescription")}</CardDescription>
      </CardHeader>
      <CardContent>
        <FieldGroup>
          <Field>
            <FieldLabel>{t("instances:create.targetLabel")}</FieldLabel>
            {projectId ? (
              <DependencyStatus
                query={targets}
                label={t("instances:create.targetLabel")}
                empty={!readyTargets.length}
              />
            ) : null}
            {targets.isSuccess ? (
              <>
                {showSearch ? (
                  <InputGroup className="max-w-sm">
                    <InputGroupInput
                      placeholder={t("machines:searchTargetsPlaceholder")}
                      aria-label={t("machines:searchTargetsPlaceholder")}
                      value={targetSearch}
                      onChange={(e) => setTargetSearch(e.target.value)}
                    />
                    <InputGroupAddon>
                      <SearchIcon />
                    </InputGroupAddon>
                    {targetSearch ? (
                      <InputGroupAddon align="inline-end">
                        <InputGroupButton
                          size="icon-xs"
                          aria-label={t("common:actions.clear")}
                          onClick={() => setTargetSearch("")}
                        >
                          <XIcon />
                        </InputGroupButton>
                      </InputGroupAddon>
                    ) : null}
                  </InputGroup>
                ) : null}
                {noSearchMatches ? (
                  <div className="flex items-center justify-between gap-3 rounded-lg border border-dashed p-4">
                    <FieldDescription>
                      {t("instances:create.emptyDependency", {
                        label: t("instances:create.targetLabel"),
                      })}
                    </FieldDescription>
                    {targetSearch ? (
                      <Button
                        type="button"
                        variant="outline"
                        size="sm"
                        onClick={() => setTargetSearch("")}
                      >
                        {t("common:actions.clear")}
                      </Button>
                    ) : null}
                  </div>
                ) : null}
                {shownCount > 0 ? (
                  <RadioCardGroup
                    aria-label={t("instances:create.targetLabel")}
                    value={targetId}
                    disabled={disabled || !projectId}
                    onValueChange={onSelectTarget}
                    className="sm:grid-cols-2"
                  >
                    {showAutoCard ? (
                      <RadioCardItem
                        value={DEFAULT_VALUE}
                        disabled={disabled || !projectId}
                        className="gap-1"
                      >
                        <div className="flex w-full items-center gap-2">
                          <ServerIcon className="size-4 shrink-0 text-muted-foreground" />
                          <span className="min-w-0 flex-1 truncate text-sm font-medium">
                            {autoLabel}
                          </span>
                          {targetId === DEFAULT_VALUE ? (
                            <CheckIcon className="size-4 shrink-0 text-foreground" />
                          ) : null}
                        </div>
                        <span className="text-xs text-muted-foreground">
                          {t("instances:create.targetAutoDesc")}
                        </span>
                      </RadioCardItem>
                    ) : null}
                    {cappedTargets.map((target) => {
                      const selected = targetId === target.id;
                      const imageIncompatible = !compatibility.targetSupportsImage(target);
                      const classIncompatible = !compatibility.targetAllowedByClass(target);
                      const incompatible = imageIncompatible || classIncompatible;
                      const metaText = imageIncompatible
                        ? t("instances:create.targetIncompatibleImage")
                        : classIncompatible
                          ? t("instances:create.targetIncompatibleClass")
                          : targetMetaLabel(target);
                      return (
                        <RadioCardItem
                          key={target.id}
                          value={target.id}
                          disabled={disabled || !projectId || (incompatible && !selected)}
                          className="gap-1"
                        >
                          <div className="flex w-full items-center gap-2">
                            <ServerIcon className="size-4 shrink-0 text-muted-foreground" />
                            <span className="min-w-0 flex-1 truncate text-sm font-medium">
                              {target.name}
                            </span>
                            {selected ? (
                              <CheckIcon className="size-4 shrink-0 text-foreground" />
                            ) : null}
                          </div>
                          <span className="text-xs text-muted-foreground">{metaText}</span>
                        </RadioCardItem>
                      );
                    })}
                  </RadioCardGroup>
                ) : null}
                {hiddenCount > 0 || effectiveExtra > 0 ? (
                  <div className="flex flex-wrap items-center gap-2">
                    {hiddenCount > 0 ? (
                      <Button
                        type="button"
                        variant="ghost"
                        size="sm"
                        className="w-fit text-muted-foreground"
                        onClick={() => setExtraTargets((prev) => prev + TARGET_BATCH_SIZE)}
                      >
                        {t("common:actions.showMore")}
                      </Button>
                    ) : null}
                    <span className="text-xs text-muted-foreground tabular-nums">
                      {t("common:table.showingOf", {
                        shown: shownMatchingCount,
                        total: totalFilteredCount,
                      })}
                    </span>
                  </div>
                ) : null}
              </>
            ) : projectId && !selectedTargetUnavailable ? (
              <FieldDescription>{t("instances:create.targetAuto")}</FieldDescription>
            ) : null}
            {selectedTargetUnavailable ? (
              <SelectionUnavailableAlert
                resetLabel={t("instances:create.targetAuto")}
                onReset={() => onSelectTarget(DEFAULT_VALUE)}
              />
            ) : null}
            {hasSandboxTarget ? (
              <DependencyStatus
                label={t("machines:sandbox.driver")}
                query={drivers}
                empty={!driverItems.length}
              />
            ) : null}
            {coldStartTarget ? (
              <Alert>
                <InfoIcon />
                <AlertDescription>{t("instances:create.coldStartTargetNotice")}</AlertDescription>
              </Alert>
            ) : null}
          </Field>
          {allowTargetFallbackApplicable ? (
            <AdvancedSection
              title={t("instances:create.advancedOptions")}
              defaultOpen={allowTargetFallback}
            >
              <Field orientation="horizontal">
                <Switch
                  id={fallbackSwitchId}
                  checked={allowTargetFallback}
                  disabled={disabled}
                  onCheckedChange={onAllowTargetFallbackChange}
                />
                <div className="flex flex-col gap-0.5">
                  <div className="flex items-center gap-1.5">
                    <FieldLabel htmlFor={fallbackSwitchId}>
                      {t("instances:create.allowTargetFallbackLabel")}
                    </FieldLabel>
                    <HelpTip content={t("instances:create.allowTargetFallbackHelp")} />
                  </div>
                </div>
              </Field>
            </AdvancedSection>
          ) : null}
        </FieldGroup>
      </CardContent>
    </Card>
  );
});

function ApiSnippetBody({
  tenant,
  nameStore,
  submitBodyWithoutName,
}: {
  tenant: string;
  nameStore: NameStore;
  submitBodyWithoutName: Omit<components["schemas"]["CreateInstanceRequest"], "name">;
}) {
  const { t } = useTranslation("instances");
  const name = useSyncExternalStore(nameStore.subscribe, nameStore.get, nameStore.get);
  const [snippetTab, setSnippetTab] = useState<"curl" | "ogctl">("curl");
  const trimmedName = name.trim();
  const snippets = buildCreateInstanceSnippets({
    tenant,
    body: {
      ...submitBodyWithoutName,
      name: trimmedName || "my-workspace",
      project_id: submitBodyWithoutName.project_id || "<PROJECT_ID>",
    },
  });
  const activeSnippet = snippetTab === "curl" ? snippets.curl : snippets.ogctl;

  return (
    <div className="flex flex-col gap-3 border-t px-4 py-3">
      <div className="flex items-center justify-between gap-2">
        <ToggleGroup
          variant="outline"
          size="sm"
          value={[snippetTab]}
          onValueChange={(v) => {
            const next = v[0] as "curl" | "ogctl" | undefined;
            if (next) setSnippetTab(next);
          }}
        >
          <ToggleGroupItem value="curl">{t("create.apiSnippetCurl")}</ToggleGroupItem>
          <ToggleGroupItem value="ogctl">{t("create.apiSnippetOgctl")}</ToggleGroupItem>
        </ToggleGroup>
        <CopyButton
          value={activeSnippet}
          label={t("create.apiSnippetTitle")}
          showLabel
          variant="outline"
        />
      </div>
      <pre className="max-h-56 overflow-auto rounded-md bg-muted p-3 font-mono text-xs/relaxed whitespace-pre">
        {activeSnippet}
      </pre>
      <p className="text-xs text-muted-foreground">{t("create.apiSnippetNote")}</p>
    </div>
  );
}

const CreateInstanceSummaryRail = memo(function CreateInstanceSummaryRail({
  tenant,
  nameStore,
  runtimesQuery: runtimes,
  defaultRuntimeVersion,
  activeProjectName,
  selectedTemplateLabel,
  selectedClassLabel,
  effectiveDisplayClass,
  selectedTargetLabel,
  effectiveAllowTargetFallback,
  compatibilityAlerts,
  canSubmitWithoutName,
  isSubmitting,
  submitBodyWithoutName,
  onCancel,
}: {
  tenant: string;
  nameStore: NameStore;
  runtimesQuery: DependencyQueryLike;
  defaultRuntimeVersion: string | undefined;
  activeProjectName: string | undefined;
  selectedTemplateLabel: string;
  selectedClassLabel: string;
  effectiveDisplayClass: InstanceClass | undefined;
  selectedTargetLabel: string;
  effectiveAllowTargetFallback: boolean;
  compatibilityAlerts: ReactNode;
  canSubmitWithoutName: boolean;
  isSubmitting: boolean;
  submitBodyWithoutName: Omit<components["schemas"]["CreateInstanceRequest"], "name">;
  onCancel: () => void;
}) {
  const { t } = useTranslation(["instances", "common"]);
  const name = useSyncExternalStore(nameStore.subscribe, nameStore.get, nameStore.get);
  const [apiOpen, setApiOpen] = useState(false);
  const trimmedName = name.trim();
  const nameValid = trimmedName.length >= 1 && trimmedName.length <= 100;
  const canSubmit = nameValid && canSubmitWithoutName && !isSubmitting;

  return (
    <div className="flex min-w-0 flex-col gap-4 xl:sticky xl:top-20 xl:self-start">
      <Card>
        <CardHeader>
          <CardTitle>{t("instances:create.summaryTitle")}</CardTitle>
          {defaultRuntimeVersion ? (
            <CardDescription className="tabular-nums">
              {t("instances:create.defaultRuntimeHint", { version: defaultRuntimeVersion })}
            </CardDescription>
          ) : null}
          <CardAction className="text-xs text-muted-foreground">
            {canSubmit
              ? t("instances:create.summaryReady")
              : t("instances:create.summaryIncomplete")}
          </CardAction>
        </CardHeader>
        <CardContent className="flex flex-col gap-4">
          <DependencyStatus
            label={t("instances:fields.runtime")}
            query={runtimes}
            empty={!defaultRuntimeVersion}
          />
          <dl className="flex flex-col gap-2.5 text-xs">
            <div className="flex items-start justify-between gap-3">
              <dt className="text-muted-foreground">{t("instances:fields.name")}</dt>
              <dd className="truncate text-right font-medium text-foreground">
                {trimmedName || t("instances:create.notSet")}
              </dd>
            </div>
            <div className="flex items-start justify-between gap-3">
              <dt className="text-muted-foreground">{t("instances:fields.project")}</dt>
              <dd className="truncate text-right text-foreground">
                {activeProjectName ?? t("instances:create.notSet")}
              </dd>
            </div>
            <div className="flex items-start justify-between gap-3">
              <dt className="text-muted-foreground">{t("instances:create.runtimeLabel")}</dt>
              <dd className="truncate text-right text-foreground">{selectedTemplateLabel}</dd>
            </div>
            <div className="flex items-start justify-between gap-3">
              <dt className="text-muted-foreground">{t("instances:create.classLabel")}</dt>
              <dd className="text-right text-foreground">{selectedClassLabel}</dd>
            </div>
            {effectiveDisplayClass ? (
              <div className="flex items-start justify-between gap-3">
                <dt className="text-muted-foreground">{t("instances:fields.resources")}</dt>
                <dd className="text-right text-muted-foreground tabular-nums">
                  {formatResources({
                    cpu_millis: effectiveDisplayClass.cpu_millis,
                    memory_bytes: effectiveDisplayClass.memory_bytes,
                    disk_bytes: effectiveDisplayClass.disk_bytes,
                  })}
                </dd>
              </div>
            ) : null}
            <div className="flex items-start justify-between gap-3">
              <dt className="text-muted-foreground">{t("instances:create.targetLabel")}</dt>
              <dd className="truncate text-right text-foreground">{selectedTargetLabel}</dd>
            </div>
            {effectiveAllowTargetFallback ? (
              <div className="flex items-start justify-between gap-3">
                <dt className="text-muted-foreground">
                  {t("instances:create.allowTargetFallbackSummaryLabel")}
                </dt>
                <dd className="truncate text-right text-foreground">
                  {t("instances:create.allowTargetFallbackEnabled")}
                </dd>
              </div>
            ) : null}
          </dl>

          {compatibilityAlerts}
          <div className="flex flex-col gap-2 pt-1">
            <Button type="submit" className="w-full" disabled={!canSubmit}>
              {isSubmitting ? <Spinner data-icon="inline-start" /> : null}
              {t("instances:create.submit")}
            </Button>
            <Button
              type="button"
              variant="outline"
              className="w-full"
              disabled={isSubmitting}
              onClick={onCancel}
            >
              {t("common:actions.cancel")}
            </Button>
          </div>
        </CardContent>
      </Card>

      <Card className="gap-0 py-0">
        <CardContent className="p-0">
          <button
            type="button"
            aria-expanded={apiOpen}
            onClick={() => setApiOpen((prev) => !prev)}
            className="flex w-full items-center justify-between gap-2 px-4 py-3 text-left text-sm font-medium text-foreground transition-colors hover:bg-muted/50 focus-visible:ring-2 focus-visible:ring-ring focus-visible:outline-hidden"
          >
            <span className="flex items-center gap-2">
              <CodeIcon className="size-4 text-muted-foreground" />
              {t("instances:create.apiSnippetTitle")}
            </span>
            {apiOpen ? (
              <ChevronDownIcon className="size-4 text-muted-foreground" />
            ) : (
              <ChevronRightIcon className="size-4 text-muted-foreground" />
            )}
          </button>
          {apiOpen ? (
            <ApiSnippetBody
              tenant={tenant}
              nameStore={nameStore}
              submitBodyWithoutName={submitBodyWithoutName}
            />
          ) : null}
        </CardContent>
      </Card>
    </div>
  );
});

function CreateInstanceForm({
  tenant,
  tenantId = tenant,
  initialProject,
  initialTemplate,
  onCancel,
}: CreateInstanceWorkspaceProps) {
  const { t, i18n } = useTranslation(["instances", "machines", "common"]);
  const queryClient = useQueryClient();
  const navigate = useNavigate();

  const [nameStore] = useState(() => createNameStore(generateWorkspaceName()));
  const [selectedProject, setSelectedProject] = useState(initialProject ?? "");
  const [instanceClass, setInstanceClass] = useState(DEFAULT_VALUE);
  const [targetId, setTargetId] = useState(DEFAULT_VALUE);
  const [allowTargetFallback, setAllowTargetFallback] = useState(false);
  const [imageChoice, setImageChoice] = useState(initialTemplate || DEFAULT_VALUE);

  const projects = useQuery({ ...tenantProjectsQuery(tenant), retry: false });
  const activeProjects = (projects.data ?? []).filter((p) => p.status === "active");
  const firstProject = activeProjects[0]?.id;
  if (!selectedProject && firstProject) setSelectedProject(firstProject);
  const projectAvailable =
    projects.isSuccess && activeProjects.some((p) => p.id === selectedProject);
  const projectId = projectAvailable ? selectedProject : "";
  const activeProject = activeProjects.find((p) => p.id === projectId);

  const classes = useQuery({
    ...instanceClassesQuery(tenant, projectId || undefined),
    enabled: Boolean(projectId),
    retry: false,
  });
  const classItems = classes.data?.items ?? EMPTY_CLASSES;
  const targets = useQuery({
    ...targetsQuery(tenant, projectId || undefined),
    select: selectNormalizedTargets,
    enabled: Boolean(projectId),
    retry: false,
  });
  const readyTargets = (targets.data?.items ?? []).filter(
    (target) => target.status === "ready" && target.role !== "builder",
  );
  const hasSandboxTarget = readyTargets.some((target) => target.type === "sandbox");
  const drivers = useQuery({
    ...sandboxDriversQuery(tenant),
    enabled: hasSandboxTarget,
    retry: false,
  });
  const driverItems = drivers.data?.items ?? EMPTY_DRIVERS;
  const driverNameByKey = buildDriverNameMap(driverItems);
  const runtimes = useQuery({
    ...instanceRuntimesQuery(tenantId),
    retry: false,
  });
  const projectImages = useQuery({
    ...projectImagesQuery(tenant, projectId),
    enabled: Boolean(projectId),
    retry: false,
  });

  const selectedTarget =
    targetId !== DEFAULT_VALUE ? readyTargets.find((x) => x.id === targetId) : undefined;
  const selectedTargetPending = targetId !== DEFAULT_VALUE && (!projectId || targets.isPending);
  const selectedTargetUnavailable =
    targetId !== DEFAULT_VALUE &&
    Boolean(projectId) &&
    !targets.isPending &&
    (!targets.isSuccess || !selectedTarget);
  const coldStartTarget = isHibernateColdStart(
    selectedTarget ? targetSandboxConfig(selectedTarget)?.capabilities : undefined,
  );

  const publishedRuntimes = (runtimes.data?.items ?? []).filter((rt) => rt.status === "published");
  const defaultRuntime = runtimes.isSuccess
    ? publishedRuntimes.find((rt) => rt.is_default)
    : undefined;

  const availableImages = projectImages.data?.items ?? [];
  const canChooseImage = projectImages.data?.can_choose ?? false;
  const canChooseStandard = projectImages.data?.can_choose_standard ?? true;
  const showImagePicker = canChooseImage && (availableImages.length > 0 || canChooseStandard);
  const defaultImageIsCustom = Boolean(projectImages.data?.effective_default?.custom_image_id);
  const defaultClass = classItems.find((item) => item.default);
  const selectedClass =
    instanceClass !== DEFAULT_VALUE
      ? classItems.find((item) => item.key === instanceClass)
      : undefined;
  const selectedClassPending = instanceClass !== DEFAULT_VALUE && (!projectId || classes.isPending);
  const selectedClassUnavailable =
    instanceClass !== DEFAULT_VALUE &&
    Boolean(projectId) &&
    !classes.isPending &&
    (!classes.isSuccess || !selectedClass);
  const selectedImagePending =
    imageChoice !== DEFAULT_VALUE && (!projectId || projectImages.isPending);
  const selectedImageUnavailable =
    imageChoice !== DEFAULT_VALUE &&
    Boolean(projectId) &&
    !projectImages.isPending &&
    (!projectImages.isSuccess ||
      !canChooseImage ||
      (imageChoice === STANDARD_IMAGE_VALUE
        ? !canChooseStandard
        : !availableImages.some((image) => image.id === imageChoice)));

  const compatibilityUnverified =
    Boolean(selectedTarget) &&
    ((!targetSupportsCustomImage(selectedTarget!) &&
      imageChoice === DEFAULT_VALUE &&
      !projectImages.isSuccess) ||
      (instanceClass === DEFAULT_VALUE && !classes.isSuccess));

  const compatibility = evaluateCreateCompatibility({
    selectedClass,
    defaultClass,
    selectedTarget,
    imageChoice,
    defaultValue: DEFAULT_VALUE,
    standardValue: STANDARD_IMAGE_VALUE,
    defaultImageIsCustom,
  });

  const targetImageCompatVerified = (target: Target) =>
    targetSupportsCustomImage(target) || imageChoice !== DEFAULT_VALUE || projectImages.isSuccess;
  let eligibleSandboxCount = 0;
  if (targets.isSuccess && classes.isSuccess) {
    for (const target of readyTargets) {
      if (
        target.type === "sandbox" &&
        targetImageCompatVerified(target) &&
        compatibility.targetSupportsImage(target) &&
        compatibility.targetAllowedByClass(target)
      ) {
        eligibleSandboxCount += 1;
        if (eligibleSandboxCount >= 2) break;
      }
    }
  }
  const allowTargetFallbackApplicable =
    !compatibilityUnverified &&
    !selectedClassUnavailable &&
    !selectedImageUnavailable &&
    targetId === DEFAULT_VALUE &&
    eligibleSandboxCount >= 2;
  if (allowTargetFallback && !allowTargetFallbackApplicable) {
    setAllowTargetFallback(false);
  }
  const effectiveAllowTargetFallback = allowTargetFallback && allowTargetFallbackApplicable;

  const submitBodyWithoutName: Omit<components["schemas"]["CreateInstanceRequest"], "name"> = {
    project_id: projectId,
    ...(instanceClass !== DEFAULT_VALUE ? { instance_class: instanceClass } : {}),
    ...(targetId !== DEFAULT_VALUE ? { target_id: targetId } : {}),
    ...(effectiveAllowTargetFallback ? { allow_target_fallback: true } : {}),
    ...(imageChoice === STANDARD_IMAGE_VALUE
      ? { use_standard_image: true }
      : imageChoice !== DEFAULT_VALUE
        ? { custom_image_id: imageChoice }
        : {}),
  };

  const create = useApiMutation({
    mutationFn: () =>
      api.instances.create({
        headers: {
          "X-OpenGent-Tenant": tenant,
          "Idempotency-Key": crypto.randomUUID(),
        },
        body: {
          name: nameStore.get().trim(),
          ...submitBodyWithoutName,
        },
      }),
    success: (res) => t("instances:create.created", { name: res.instance.name }),
    toastError: false,
    onSuccess: async (res) => {
      await invalidateInstanceViews(queryClient, tenant);
      nameStore.set(generateWorkspaceName());
      setInstanceClass(DEFAULT_VALUE);
      setTargetId(DEFAULT_VALUE);
      setAllowTargetFallback(false);
      setImageChoice(DEFAULT_VALUE);
      onCancel();
      void navigate({
        to: "/t/$tenantSlug/instances/$instanceId",
        params: { tenantSlug: tenant, instanceId: res.instance.id },
      });
    },
  });

  const handleCancel = () => {
    if (!create.isPending) {
      create.reset();
      onCancel();
    }
  };

  const targetMetaLabel = (target: Target) => {
    const sb = targetSandboxConfig(target);
    if (target.type === "sandbox" && sb) {
      const mapped = driverNameByKey.get(sb.driver);
      if (mapped) return mapped;
      return i18n.exists(`machines:sandbox.drivers.${sb.driver}`)
        ? t(`machines:sandbox.drivers.${sb.driver}` as never)
        : sb.driver;
    }
    return i18n.exists(`machines:types.${target.type}`)
      ? t(`machines:types.${target.type}` as never)
      : target.type;
  };

  const targetTypeLabel = (target: Target) => {
    const meta = targetMetaLabel(target);
    return target.type === "sandbox" && targetSandboxConfig(target)
      ? t("instances:create.targetSandboxOption", { name: target.name, driver: meta })
      : t("instances:create.targetOption", { name: target.name, type: meta });
  };

  const canSubmitWithoutName =
    Boolean(projectId) &&
    !selectedTargetPending &&
    !selectedTargetUnavailable &&
    !selectedClassPending &&
    !selectedClassUnavailable &&
    !selectedImagePending &&
    !selectedImageUnavailable &&
    !compatibilityUnverified &&
    compatibility.compatible;

  const canFallbackToStandardImage = canChooseImage && canChooseStandard;
  const canFallbackToDefaultImage = imageChoice !== DEFAULT_VALUE && !defaultImageIsCustom;

  const compatibilityAlerts =
    compatibility.incompatibilities.length > 0 ? (
      <div className="flex flex-col gap-2">
        {compatibility.incompatibilities.includes("target_custom_image_unsupported") ? (
          <div role="alert" className="flex flex-col items-start gap-2 rounded-md border p-3">
            <FieldError>{t("instances:create.targetCustomImageUnsupported")}</FieldError>
            <div className="flex flex-wrap gap-2">
              <Button
                type="button"
                size="sm"
                variant="outline"
                onClick={() => setTargetId(DEFAULT_VALUE)}
              >
                {t("instances:create.targetAuto")}
              </Button>
              {canFallbackToStandardImage ? (
                <Button
                  type="button"
                  size="sm"
                  variant="outline"
                  onClick={() => setImageChoice(STANDARD_IMAGE_VALUE)}
                >
                  {t("instances:create.imageStandard")}
                </Button>
              ) : null}
              {canFallbackToDefaultImage ? (
                <Button
                  type="button"
                  size="sm"
                  variant="outline"
                  onClick={() => setImageChoice(DEFAULT_VALUE)}
                >
                  {t("instances:create.imageDefault")}
                </Button>
              ) : null}
            </div>
          </div>
        ) : null}
        {compatibility.incompatibilities.includes("class_target_type_mismatch") ? (
          <div role="alert" className="flex flex-col items-start gap-2 rounded-md border p-3">
            <FieldError>{t("instances:create.classTargetTypeMismatch")}</FieldError>
            <div className="flex flex-wrap gap-2">
              <Button
                type="button"
                size="sm"
                variant="outline"
                onClick={() => setTargetId(DEFAULT_VALUE)}
              >
                {t("instances:create.targetAuto")}
              </Button>
              {instanceClass !== DEFAULT_VALUE && compatibility.defaultClassAllowedByTarget ? (
                <Button
                  type="button"
                  size="sm"
                  variant="outline"
                  onClick={() => setInstanceClass(DEFAULT_VALUE)}
                >
                  {defaultClass ? defaultClass.name : t("instances:create.classDefault")}
                </Button>
              ) : null}
            </div>
          </div>
        ) : null}
      </div>
    ) : null;

  const selectedTemplateLabel =
    imageChoice === DEFAULT_VALUE
      ? t("instances:create.imageDefault")
      : imageChoice === STANDARD_IMAGE_VALUE
        ? t("instances:create.imageStandard")
        : (availableImages.find((img) => img.id === imageChoice)?.name ?? imageChoice);

  const effectiveDisplayClass = selectedClass ?? defaultClass;
  const selectedClassLabel = effectiveDisplayClass
    ? effectiveDisplayClass.name
    : t("instances:create.classDefault");
  const radioClassValue =
    instanceClass === DEFAULT_VALUE && defaultClass ? defaultClass.key : instanceClass;
  const showImageCard =
    (projectImages.isSuccess && showImagePicker) ||
    projectImages.isError ||
    selectedImageUnavailable;
  const imageStep = showImageCard ? 2 : null;
  const sizeStep = showImageCard ? 3 : 2;
  const machineStep = showImageCard ? 4 : 3;

  const selectedTargetLabel = selectedTarget
    ? targetTypeLabel(selectedTarget)
    : t("instances:create.targetAuto");

  return (
    <div className="flex flex-col gap-6">
      <div className="flex flex-col gap-2">
        <Button
          type="button"
          variant="ghost"
          size="sm"
          className="-ml-2 w-fit text-muted-foreground hover:text-foreground"
          onClick={handleCancel}
        >
          <ChevronLeftIcon data-icon="inline-start" />
          {t("instances:create.backToList")}
        </Button>
        <PageHeader title={t("instances:create.title")} />
      </div>

      <form
        noValidate
        className="grid gap-6 xl:grid-cols-[minmax(0,1fr)_22rem]"
        onSubmit={(e) => {
          e.preventDefault();
          const trimmed = nameStore.get().trim();
          if (
            trimmed.length >= 1 &&
            trimmed.length <= 100 &&
            canSubmitWithoutName &&
            !create.isPending
          ) {
            create.mutate();
          }
        }}
      >
        <div className="flex min-w-0 flex-col gap-6">
          {create.error ? <ErrorAlert error={create.error} /> : null}

          <Card>
            <CardHeader>
              <div className="flex items-center gap-2.5">
                <StepBadge step={1} />
                <CardTitle>{t("instances:create.stepBasicTitle")}</CardTitle>
              </div>
              <CardDescription>{t("instances:create.stepBasicDescription")}</CardDescription>
            </CardHeader>
            <CardContent>
              <FieldGroup>
                <div className="grid gap-4 sm:grid-cols-2">
                  <InstanceNameField nameStore={nameStore} disabled={create.isPending} />

                  <Field>
                    <FieldLabel>{t("instances:fields.project")}</FieldLabel>
                    <DependencyStatus
                      label={t("instances:fields.project")}
                      query={projects}
                      empty={false}
                    />
                    {projects.isSuccess && selectedProject && !projectAvailable ? (
                      <FieldError>{t("instances:create.selectionUnavailable")}</FieldError>
                    ) : null}
                    {projects.isSuccess && activeProjects.length === 0 ? (
                      <FieldDescription>{t("instances:create.noProjects")}</FieldDescription>
                    ) : (
                      <OptionSelect
                        label={t("instances:fields.project")}
                        placeholder={t("instances:create.projectPlaceholder")}
                        value={projectId || undefined}
                        disabled={
                          create.isPending || !projects.isSuccess || activeProjects.length === 0
                        }
                        options={activeProjects.map((p) => ({ value: p.id, label: p.name }))}
                        onChange={(nextProject) => {
                          setSelectedProject(nextProject);
                          setInstanceClass(DEFAULT_VALUE);
                          setTargetId(DEFAULT_VALUE);
                          setAllowTargetFallback(false);
                          setImageChoice(DEFAULT_VALUE);
                        }}
                      />
                    )}
                  </Field>
                </div>
              </FieldGroup>
            </CardContent>
          </Card>

          {showImageCard && imageStep !== null ? (
            <TemplateSelectorCard
              step={imageStep}
              projectId={projectId}
              projectImagesQuery={projectImages}
              availableImages={availableImages}
              showImagePicker={showImagePicker}
              canChooseStandard={canChooseStandard}
              imageChoice={imageChoice}
              selectedImageUnavailable={selectedImageUnavailable}
              compatibility={compatibility}
              disabled={create.isPending}
              onSelectImage={setImageChoice}
            />
          ) : null}

          <ClassSelectorCard
            step={sizeStep}
            projectId={projectId}
            classesQuery={classes}
            classItems={classItems}
            defaultClass={defaultClass}
            instanceClass={instanceClass}
            radioClassValue={radioClassValue}
            selectedClassUnavailable={selectedClassUnavailable}
            compatibility={compatibility}
            disabled={create.isPending}
            onSelectClass={setInstanceClass}
          />

          <TargetSelectorCard
            step={machineStep}
            projectId={projectId}
            targetsQuery={targets}
            driversQuery={drivers}
            driverItems={driverItems}
            driverNameByKey={driverNameByKey}
            readyTargets={readyTargets}
            hasSandboxTarget={hasSandboxTarget}
            targetId={targetId}
            selectedTargetUnavailable={selectedTargetUnavailable}
            coldStartTarget={coldStartTarget}
            compatibility={compatibility}
            allowTargetFallbackApplicable={allowTargetFallbackApplicable}
            allowTargetFallback={allowTargetFallback}
            disabled={create.isPending}
            onSelectTarget={setTargetId}
            onAllowTargetFallbackChange={setAllowTargetFallback}
          />
        </div>

        <CreateInstanceSummaryRail
          tenant={tenant}
          nameStore={nameStore}
          runtimesQuery={runtimes}
          defaultRuntimeVersion={defaultRuntime?.version}
          activeProjectName={activeProject?.name}
          selectedTemplateLabel={selectedTemplateLabel}
          selectedClassLabel={selectedClassLabel}
          effectiveDisplayClass={effectiveDisplayClass}
          selectedTargetLabel={selectedTargetLabel}
          effectiveAllowTargetFallback={effectiveAllowTargetFallback}
          compatibilityAlerts={compatibilityAlerts}
          canSubmitWithoutName={canSubmitWithoutName}
          isSubmitting={create.isPending}
          submitBodyWithoutName={submitBodyWithoutName}
          onCancel={handleCancel}
        />
      </form>
    </div>
  );
}
