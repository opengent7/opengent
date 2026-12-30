export const DYNAMIC_SYSTEM_ACTIONS: readonly string[];

export const TAG_TO_AUDIT_RESOURCE_TYPE: Readonly<Record<string, string>>;

export function tagToAuditResourceType(tag: string): string;

export function parseOpenApiWriteOps(specText: string): {
  opIds: string[];
  tags: Set<string>;
};

export function collectGoAuditLiteralsFromSource(source: string): {
  actions: Set<string>;
  resourceTypes: Set<string>;
};

export function collectGoAuditLiterals(dir: string): {
  actions: Set<string>;
  resourceTypes: Set<string>;
};

export function checkAuditLabels(
  repoRoot?: string,
  options?: {
    minOpIds?: number;
    minGoActions?: number;
    minGoResourceTypes?: number;
  },
): {
  ok: boolean;
  problems: string[];
  counts: {
    openApiWriteOps: number;
    dynamicActions: number;
    openApiTags: number;
    goActions: number;
    goResourceTypes: number;
  };
};
