type OptionalKeys<T> = {
  [K in keyof T]-?: undefined extends T[K] ? K : never;
}[keyof T];
type RequiredKeys<T> = Exclude<keyof T, OptionalKeys<T>>;
type OptionalizeUndefined<T> = {
  [K in RequiredKeys<T>]: T[K];
} & {
  [K in OptionalKeys<T>]?: T[K];
};
type Prettify<T> = { [K in keyof T]: T[K] } & {};

export interface SearchSchema<TOutput, TInput = Partial<TOutput>> {
  readonly types: {
    readonly input: TInput;
    readonly output: TOutput;
  };
  readonly _zod: {
    readonly input: TInput;
    readonly output: TOutput;
  };
  parse(input: unknown): TOutput;
}

export type InferSearch<S> = S extends SearchSchema<infer TOutput, unknown> ? TOutput : never;

export function defineSearchSchema<TRaw extends Record<string, unknown>>(
  parser: (raw: Record<string, unknown>) => TRaw,
): SearchSchema<
  Prettify<OptionalizeUndefined<TRaw>>,
  Partial<Prettify<OptionalizeUndefined<TRaw>>>
> {
  type TOutput = Prettify<OptionalizeUndefined<TRaw>>;
  type TInput = Partial<TOutput>;
  return {
    types: undefined as unknown as { readonly input: TInput; readonly output: TOutput },
    _zod: undefined as unknown as { readonly input: TInput; readonly output: TOutput },
    parse(input: unknown): TOutput {
      const record = input && typeof input === "object" ? (input as Record<string, unknown>) : {};
      return parser(record) as unknown as TOutput;
    },
  };
}

export function parseOptionalString(value: unknown): string | undefined {
  return typeof value === "string" ? value : undefined;
}

export function parseString(value: unknown, fallback = ""): string {
  return typeof value === "string" ? value : fallback;
}

export function parseTrimmedString(value: unknown): string | undefined {
  if (typeof value === "string") {
    const trimmed = value.trim();
    return trimmed.length > 0 ? trimmed : undefined;
  }
  if (typeof value === "number" || typeof value === "boolean") {
    return String(value);
  }
  return undefined;
}

export function optionalSearchString(): { parse: (value: unknown) => string | undefined } {
  return { parse: parseTrimmedString };
}

export function parseEnum<const T extends readonly string[]>(
  values: T,
  value: unknown,
): T[number] | undefined;
export function parseEnum<const T extends readonly string[]>(
  values: T,
  value: unknown,
  fallback: T[number],
): T[number];
export function parseEnum<const T extends readonly string[]>(
  values: T,
  value: unknown,
  fallback?: T[number],
): T[number] | undefined {
  if (typeof value === "string" && values.includes(value)) {
    return value as T[number];
  }
  return fallback;
}

export function parseLiteral<const T extends string>(literal: T, value: unknown, fallback: T): T {
  return value === literal ? literal : fallback;
}

export function parseBoolean(value: unknown): boolean | undefined {
  return typeof value === "boolean" ? value : undefined;
}

export function parseStringArray(value: unknown): string[] | undefined {
  if (typeof value === "string") return [value];
  if (Array.isArray(value) && value.every((item): item is string => typeof item === "string")) {
    return value;
  }
  return undefined;
}

export function parseIntInRange(value: unknown, min: number, max: number): number | undefined;
export function parseIntInRange(value: unknown, min: number, max: number, fallback: number): number;
export function parseIntInRange(
  value: unknown,
  min: number,
  max: number,
  fallback?: number,
): number | undefined {
  let num: number;
  if (typeof value === "number") {
    num = value;
  } else if (typeof value === "string") {
    const trimmed = value.trim();
    if (trimmed.length === 0) return fallback;
    num = Number(trimmed);
  } else {
    return fallback;
  }
  if (!Number.isInteger(num) || num < min || num > max) {
    return fallback;
  }
  return num;
}

export function parseNumberEnum<const T extends readonly [number, ...number[]]>(
  values: T,
  value: unknown,
  fallback: T[number],
): T[number] {
  let num: number;
  if (typeof value === "number") {
    num = value;
  } else if (typeof value === "string") {
    const trimmed = value.trim();
    num = trimmed.length > 0 ? Number(trimmed) : Number.NaN;
  } else {
    return fallback;
  }
  if ((values as readonly number[]).includes(num)) {
    return num as T[number];
  }
  return fallback;
}

const ISO_DATE_RE = /^(\d{4})-(\d{2})-(\d{2})$/;

export function isValidIsoDate(value: unknown): value is string {
  if (typeof value !== "string") return false;
  const match = ISO_DATE_RE.exec(value);
  if (!match) return false;
  const year = Number(match[1]);
  const month = Number(match[2]);
  const day = Number(match[3]);
  if (month < 1 || month > 12 || day < 1 || day > 31) return false;
  const date = new Date(0);
  date.setUTCFullYear(year, month - 1, day);
  return (
    date.getUTCFullYear() === year && date.getUTCMonth() === month - 1 && date.getUTCDate() === day
  );
}

export function parseIsoDate(value: unknown): string | undefined {
  return isValidIsoDate(value) ? value : undefined;
}

export function parseRefinedString(
  value: unknown,
  predicate: (v: string) => boolean,
): string | undefined {
  return typeof value === "string" && predicate(value) ? value : undefined;
}
