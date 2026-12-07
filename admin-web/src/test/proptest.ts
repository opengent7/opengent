/**
 * Lightweight, zero-dependency deterministic property-based testing harness with
 * seeded PRNG (Mulberry32), shrinking, and model-based command-sequence execution.
 */

export interface Random {
  /** Uniform float in [0, 1). */
  next(): number;
  /** Uniform integer in [min, max] inclusive. */
  int(min: number, max: number): number;
  /** Uniform boolean with probability `pTrue` (default 0.5). */
  bool(pTrue?: number): boolean;
  /** Pick uniformly from a non-empty array. */
  pick<T>(items: readonly T[]): T;
}

export function createRandom(seed: number): Random {
  let state = seed >>> 0;
  const next = (): number => {
    state = (state + 0x6d2b79f5) >>> 0;
    let t = Math.imul(state ^ (state >>> 15), 1 | state);
    t = (t + Math.imul(t ^ (t >>> 7), 61 | t)) ^ t;
    return ((t ^ (t >>> 14)) >>> 0) / 0x100000000;
  };
  const int = (min: number, max: number): number => {
    if (max < min) throw new RangeError(`int range invalid: [${min}, ${max}]`);
    if (min === max) return min;
    return min + Math.floor(next() * (max - min + 1));
  };
  const bool = (pTrue = 0.5): boolean => next() < pTrue;
  const pick = <T>(items: readonly T[]): T => {
    if (items.length === 0) throw new RangeError("cannot pick from empty array");
    return items[int(0, items.length - 1)]!;
  };
  return { next, int, bool, pick };
}

export interface Arbitrary<T> {
  generate(rng: Random): T;
  shrink(value: T): Iterable<T>;
}

function* shrinkInteger(value: number, min: number, max: number): Iterable<number> {
  const target = min <= 0 && max >= 0 ? 0 : min > 0 ? min : max;
  if (value === target) return;
  const seen = new Set<number>([value]);
  const emit = (n: number): number | null => {
    const clamped = Math.max(min, Math.min(max, n));
    if (seen.has(clamped)) return null;
    seen.add(clamped);
    return clamped;
  };
  const first = emit(target);
  if (first !== null) yield first;
  let diff = value - target;
  while (Math.abs(diff) > 1) {
    diff = diff > 0 ? Math.floor(diff / 2) : Math.ceil(diff / 2);
    const candidate = emit(value - diff);
    if (candidate !== null) yield candidate;
  }
  const step = value > target ? value - 1 : value + 1;
  const adjacent = emit(step);
  if (adjacent !== null) yield adjacent;
}

function* shrinkArray<T>(
  items: readonly T[],
  minLength: number,
  shrinkElem: (value: T) => Iterable<T>,
): Iterable<T[]> {
  if (items.length > minLength) {
    if (minLength === 0) yield [];
    // Binary-chop chunks first for fast shrinking of large failing sequences.
    let chunk = Math.floor(items.length / 2);
    while (chunk >= 1) {
      for (let i = 0; i < items.length; i += chunk) {
        const next = [...items.slice(0, i), ...items.slice(i + chunk)];
        if (next.length >= minLength && next.length < items.length) {
          yield next;
        }
      }
      chunk = Math.floor(chunk / 2);
    }
  }
  for (let i = 0; i < items.length; i++) {
    for (const shrunk of shrinkElem(items[i]!)) {
      const next = items.slice();
      next[i] = shrunk;
      yield next;
    }
  }
}

export const arb = {
  constant<T>(value: T): Arbitrary<T> {
    return {
      generate: () => value,
      *shrink() {},
    };
  },

  boolean(): Arbitrary<boolean> {
    return {
      generate: (rng) => rng.bool(),
      *shrink(value) {
        if (value) yield false;
      },
    };
  },

  integer(min: number, max: number): Arbitrary<number> {
    return {
      generate: (rng) => rng.int(min, max),
      shrink: (value) => shrinkInteger(value, min, max),
    };
  },

  constantFrom<const T extends readonly unknown[]>(...values: T): Arbitrary<T[number]> {
    if (values.length === 0) throw new RangeError("constantFrom requires at least one value");
    return {
      generate: (rng) => rng.pick(values),
      *shrink(value) {
        const idx = values.indexOf(value);
        if (idx > 0) yield values[0]!;
      },
    };
  },

  oneOf<T>(...arbs: readonly Arbitrary<T>[]): Arbitrary<T> {
    if (arbs.length === 0) throw new RangeError("oneOf requires at least one arbitrary");
    return {
      generate: (rng) => rng.pick(arbs).generate(rng),
      *shrink(value) {
        for (const candidate of arbs) {
          for (const shrunk of candidate.shrink(value)) {
            yield shrunk;
            break;
          }
        }
      },
    };
  },

  option<T>(inner: Arbitrary<T>, nilWeight = 0.25): Arbitrary<T | undefined> {
    return {
      generate: (rng) => (rng.bool(nilWeight) ? undefined : inner.generate(rng)),
      *shrink(value) {
        if (value === undefined) return;
        yield undefined;
        yield* inner.shrink(value);
      },
    };
  },

  string(opts?: { minLength?: number; maxLength?: number; alphabet?: string }): Arbitrary<string> {
    const minLength = opts?.minLength ?? 0;
    const maxLength = opts?.maxLength ?? 16;
    const alphabet =
      opts?.alphabet ?? "abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789-_./ ";
    return {
      generate(rng) {
        const len = rng.int(minLength, maxLength);
        let out = "";
        for (let i = 0; i < len; i++) {
          out += alphabet[rng.int(0, alphabet.length - 1)]!;
        }
        return out;
      },
      *shrink(value) {
        if (value.length > minLength) {
          if (minLength === 0) yield "";
          const half = Math.max(minLength, Math.floor(value.length / 2));
          if (half < value.length) {
            yield value.slice(0, half);
            yield value.slice(value.length - half);
          }
          for (let i = 0; i < value.length && i < 12; i++) {
            const next = value.slice(0, i) + value.slice(i + 1);
            if (next.length >= minLength) yield next;
          }
        }
      },
    };
  },

  array<T>(elem: Arbitrary<T>, opts?: { minLength?: number; maxLength?: number }): Arbitrary<T[]> {
    const minLength = opts?.minLength ?? 0;
    const maxLength = opts?.maxLength ?? 12;
    return {
      generate(rng) {
        const len = rng.int(minLength, maxLength);
        const out: T[] = [];
        for (let i = 0; i < len; i++) {
          out.push(elem.generate(rng));
        }
        return out;
      },
      shrink: (value) => shrinkArray(value, minLength, (item) => elem.shrink(item)),
    };
  },

  tuple<T extends readonly unknown[]>(...arbs: { [K in keyof T]: Arbitrary<T[K]> }): Arbitrary<T> {
    return {
      generate: (rng) => arbs.map((a) => a.generate(rng)) as unknown as T,
      *shrink(value) {
        for (let i = 0; i < arbs.length; i++) {
          for (const shrunk of arbs[i]!.shrink(value[i])) {
            const copy = [...value] as unknown[];
            copy[i] = shrunk;
            yield copy as unknown as T;
          }
        }
      },
    };
  },

  record<T extends Record<string, unknown>>(shape: {
    [K in keyof T]: Arbitrary<T[K]>;
  }): Arbitrary<T> {
    const keys = Object.keys(shape) as (keyof T)[];
    return {
      generate(rng) {
        const out = {} as T;
        for (const k of keys) {
          out[k] = shape[k].generate(rng);
        }
        return out;
      },
      *shrink(value) {
        for (const k of keys) {
          for (const shrunk of shape[k].shrink(value[k])) {
            yield { ...value, [k]: shrunk };
          }
        }
      },
    };
  },

  map<A, B>(inner: Arbitrary<A>, fn: (a: A) => B): Arbitrary<B> {
    return {
      generate: (rng) => fn(inner.generate(rng)),
      *shrink() {},
    };
  },

  filter<T>(inner: Arbitrary<T>, pred: (value: T) => boolean, maxAttempts = 200): Arbitrary<T> {
    return {
      generate(rng) {
        for (let i = 0; i < maxAttempts; i++) {
          const v = inner.generate(rng);
          if (pred(v)) return v;
        }
        throw new Error(`arb.filter exceeded ${maxAttempts} attempts`);
      },
      *shrink(value) {
        for (const shrunk of inner.shrink(value)) {
          if (pred(shrunk)) yield shrunk;
        }
      },
    };
  },
};

export type ForAllOptions = {
  numRuns?: number;
  seed?: number;
  maxShrinkSteps?: number;
};

function defaultSeed(explicit?: number): number {
  if (explicit !== undefined) return explicit >>> 0;
  const fromEnv =
    typeof process !== "undefined" && process.env?.PROPTEST_SEED
      ? Number.parseInt(process.env.PROPTEST_SEED, 10)
      : Number.NaN;
  return Number.isFinite(fromEnv) ? fromEnv >>> 0 : 0x5f3759df;
}

function formatValue(value: unknown): string {
  try {
    return JSON.stringify(value, (_k, v: unknown) => (v instanceof Set ? [...v] : v));
  } catch {
    return String(value);
  }
}

export function forAll<T>(
  arbitrary: Arbitrary<T>,
  predicate: (value: T) => boolean | void,
  options?: ForAllOptions,
): void {
  const numRuns = options?.numRuns ?? 150;
  const seed = defaultSeed(options?.seed);
  const maxShrinkSteps = options?.maxShrinkSteps ?? 200;
  const rng = createRandom(seed);

  const check = (value: T): { ok: true } | { ok: false; error: unknown } => {
    try {
      const res = predicate(value);
      if (res === false) {
        return { ok: false, error: new Error("Property returned false") };
      }
      return { ok: true };
    } catch (error) {
      return { ok: false, error };
    }
  };

  for (let run = 0; run < numRuns; run++) {
    const initial = arbitrary.generate(rng);
    const first = check(initial);
    if (first.ok) continue;

    let best = initial;
    let bestError = first.error;
    let shrinks = 0;
    let improved = true;
    while (improved && shrinks < maxShrinkSteps) {
      improved = false;
      for (const candidate of arbitrary.shrink(best)) {
        shrinks += 1;
        const next = check(candidate);
        if (!next.ok) {
          best = candidate;
          bestError = next.error;
          improved = true;
          break;
        }
        if (shrinks >= maxShrinkSteps) break;
      }
    }

    const cause = bestError instanceof Error ? bestError.message : String(bestError);
    throw new Error(
      `Property failed after ${run + 1} run(s) [seed=${seed}, shrinks=${shrinks}]\n` +
        `Counterexample: ${formatValue(best)}\n` +
        `Cause: ${cause}`,
      { cause: bestError },
    );
  }
}

export interface Command<Model, Real> {
  readonly name: string;
  check?(model: Readonly<Model>): boolean;
  run(model: Model, real: Real): void;
}

export type RunCommandsOptions<Model, Real> = ForAllOptions & {
  minLength?: number;
  maxLength?: number;
  setup: () => { model: Model; real: Real };
  teardown?: (ctx: { model: Model; real: Real }) => void;
};

export function runCommands<Model, Real>(
  commandArb: Arbitrary<Command<Model, Real>>,
  options: RunCommandsOptions<Model, Real>,
): void {
  const seqArb = arb.array(commandArb, {
    minLength: options.minLength ?? 1,
    maxLength: options.maxLength ?? 25,
  });

  forAll(
    seqArb,
    (sequence) => {
      const ctx = options.setup();
      const executed: string[] = [];
      try {
        for (const cmd of sequence) {
          if (cmd.check && !cmd.check(ctx.model)) continue;
          executed.push(cmd.name);
          cmd.run(ctx.model, ctx.real);
        }
      } catch (err) {
        const msg = err instanceof Error ? err.message : String(err);
        throw new Error(`Command trace [${executed.join(" -> ")}]: ${msg}`, { cause: err });
      } finally {
        options.teardown?.(ctx);
      }
    },
    {
      numRuns: options.numRuns ?? 120,
      seed: options.seed,
      maxShrinkSteps: options.maxShrinkSteps,
    },
  );
}
