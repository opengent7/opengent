import type { components } from "@opengent/sdk";
import { describe, expect, it } from "vite-plus/test";

import { CAPABILITY_NAME_RE, valueRowsValid } from "~/features/capabilities/limits";
import { isForbiddenMcpHeader, isReservedEnvName } from "~/features/capabilities/secretFilter";
import { arb, forAll } from "~/test/proptest";

type ValueRef = components["schemas"]["SecretValueRef"];

const ENV_FIRST = "ABCDEFGHIJKLMNOPQRSTUVWXYZ_";
const ENV_REST = "ABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789_";
const HEADER_CHARS = "ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789-";
const SAFE_VALUE_CHARS =
  "abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789-_.:/=@+!#$%^&*()[]{} ";
const CONTROL_CHARS = [
  ...Array.from({ length: 32 }, (_, i) => String.fromCharCode(i)),
  String.fromCharCode(0x7f),
];

const envNameArb = arb.map(
  arb.tuple(
    arb.string({ minLength: 1, maxLength: 1, alphabet: ENV_FIRST }),
    arb.string({ minLength: 0, maxLength: 24, alphabet: ENV_REST }),
  ),
  ([head, tail]) => {
    const candidate = `${head}${tail}`;
    return isReservedEnvName(candidate) ? `APP_${candidate}` : candidate;
  },
);

const headerNameArb = arb.map(
  arb.string({ minLength: 1, maxLength: 28, alphabet: HEADER_CHARS }),
  (candidate) => (isForbiddenMcpHeader(candidate) ? `X-${candidate}` : candidate),
);

const safeValueArb = arb.string({ minLength: 1, maxLength: 48, alphabet: SAFE_VALUE_CHARS });
const safePrefixArb = arb.string({ minLength: 0, maxLength: 32, alphabet: SAFE_VALUE_CHARS });
const secretIdArb = arb.map(
  arb.string({ minLength: 1, maxLength: 12, alphabet: "abcdefghijklmnopqrstuvwxyz0123456789_" }),
  (s) => `sec_${s}`,
);
const controlCharArb = arb.constantFrom(...CONTROL_CHARS);

function validRowArb(kind: "env" | "header") {
  const nameArb = kind === "env" ? envNameArb : headerNameArb;
  const literalRow = arb.map(arb.tuple(nameArb, safeValueArb), ([name, value]): ValueRef => ({
    name,
    value,
  }));
  const secretRow = arb.map(
    arb.tuple(nameArb, secretIdArb, arb.option(safePrefixArb, 0.3)),
    ([name, secret_id, prefix]): ValueRef => ({
      name,
      secret_id,
      ...(prefix !== undefined ? { prefix } : {}),
    }),
  );
  return arb.oneOf(literalRow, secretRow);
}

function uniqueRowsArb(kind: "env" | "header", minLength: number, maxLength: number) {
  return arb.map(arb.array(validRowArb(kind), { minLength, maxLength }), (rows) => {
    const seen = new Set<string>();
    const out: ValueRef[] = [];
    for (const r of rows) {
      const k = r.name.toLowerCase();
      if (seen.has(k)) continue;
      seen.add(k);
      out.push(r);
    }
    return out;
  });
}

function flipCase(name: string, mask: number): string {
  let out = "";
  for (let i = 0; i < name.length; i++) {
    const ch = name[i]!;
    const flip = ((mask >>> (i % 31)) & 1) === 1;
    out += flip ? (ch === ch.toLowerCase() ? ch.toUpperCase() : ch.toLowerCase()) : ch;
  }
  return out;
}

describe("capabilities limits property tests (F10)", () => {
  it("accepts all valid env (<=50) and header (<=20) specs with unique names and valid value/secret_id/prefix", () => {
    forAll(
      uniqueRowsArb("env", 0, 50),
      (rows) => {
        expect(valueRowsValid(rows, "env")).toBe(true);
      },
      { numRuns: 200, seed: 301 },
    );

    forAll(
      uniqueRowsArb("header", 0, 20),
      (rows) => {
        expect(valueRowsValid(rows, "header")).toBe(true);
      },
      { numRuns: 200, seed: 302 },
    );
  });

  it("rejects every case-insensitive duplicate name in both env and header rows", () => {
    forAll(
      arb.tuple(
        arb.constantFrom("env" as const, "header" as const),
        arb.integer(1, 10),
        arb.integer(0, 0x7fffffff),
      ),
      ([kind, _unused, mask]) => {
        const baseArb = uniqueRowsArb(kind, 1, kind === "env" ? 20 : 12);
        forAll(
          arb.tuple(baseArb, arb.integer(0, 19)),
          ([rows, pickIdx]) => {
            if (rows.length === 0) return;
            const target = rows[pickIdx % rows.length]!;
            const dupName = kind === "header" ? flipCase(target.name, mask) : target.name;
            const dupRow: ValueRef = { name: dupName, value: "dup" };
            const withDup = [...rows, dupRow];
            expect(valueRowsValid(withDup, kind)).toBe(false);
          },
          { numRuns: 8, seed: 303 + mask },
        );
      },
      { numRuns: 35, seed: 303 },
    );
  });

  it("rejects every control character (0x00..0x1f, 0x7f) in value or prefix", () => {
    forAll(
      arb.tuple(
        arb.constantFrom("env" as const, "header" as const),
        controlCharArb,
        arb.string({ minLength: 0, maxLength: 10, alphabet: SAFE_VALUE_CHARS }),
        arb.string({ minLength: 0, maxLength: 10, alphabet: SAFE_VALUE_CHARS }),
        arb.boolean(),
      ),
      ([kind, ctrl, pre, post, inPrefix]) => {
        const name = kind === "env" ? "MY_VAR" : "X-My-Header";
        const poisoned = `${pre}${ctrl}${post}`;
        const row: ValueRef = inPrefix
          ? { name, secret_id: "sec_1", prefix: poisoned }
          : { name, value: poisoned };
        expect(valueRowsValid([row], kind)).toBe(false);
      },
      { numRuns: 250, seed: 304 },
    );
  });

  it("rejects every row with BOTH secret_id and value, NEITHER secret_id nor value, or prefix without secret_id", () => {
    forAll(
      arb.tuple(
        arb.constantFrom("env" as const, "header" as const),
        safeValueArb,
        secretIdArb,
        arb.string({ minLength: 1, maxLength: 16, alphabet: SAFE_VALUE_CHARS }),
      ),
      ([kind, val, secretId, nonEmptyPrefix]) => {
        const name = kind === "env" ? "TOKEN_A" : "X-Token-A";
        // Both secret_id and value
        expect(valueRowsValid([{ name, secret_id: secretId, value: val }], kind)).toBe(false);
        // Neither secret_id nor non-empty value
        expect(valueRowsValid([{ name }], kind)).toBe(false);
        expect(valueRowsValid([{ name, value: "" }], kind)).toBe(false);
        expect(valueRowsValid([{ name, secret_id: "", value: "" }], kind)).toBe(false);
        // Prefix without secret_id (with or without literal value)
        expect(valueRowsValid([{ name, value: val, prefix: nonEmptyPrefix }], kind)).toBe(false);
        expect(valueRowsValid([{ name, prefix: nonEmptyPrefix }], kind)).toBe(false);
      },
      { numRuns: 200, seed: 305 },
    );
  });

  it("enforces row count (50 env / 20 header) and length bounds (value <= 1024, prefix <= 32)", () => {
    forAll(
      arb.tuple(arb.integer(1025, 1100), arb.integer(33, 64)),
      ([valLen, prefixLen]) => {
        expect(valueRowsValid([{ name: "A", value: "x".repeat(valLen) }], "env")).toBe(false);
        expect(
          valueRowsValid([{ name: "A", secret_id: "sec_1", prefix: "p".repeat(prefixLen) }], "env"),
        ).toBe(false);
      },
      { numRuns: 80, seed: 306 },
    );

    forAll(
      arb.tuple(arb.integer(51, 60), arb.integer(21, 30)),
      ([envCount, headerCount]) => {
        const envRows: ValueRef[] = Array.from({ length: envCount }, (_, i) => ({
          name: `E_${i}`,
          value: "ok",
        }));
        const headerRows: ValueRef[] = Array.from({ length: headerCount }, (_, i) => ({
          name: `X-H-${i}`,
          value: "ok",
        }));
        expect(valueRowsValid(envRows, "env")).toBe(false);
        expect(valueRowsValid(headerRows, "header")).toBe(false);
      },
      { numRuns: 40, seed: 307 },
    );
  });

  it("CAPABILITY_NAME_RE matches valid 1..64 lowercase alphanumeric/hyphen names and rejects invalid ones", () => {
    const validCapArb = arb.map(
      arb.tuple(
        arb.string({
          minLength: 1,
          maxLength: 1,
          alphabet: "abcdefghijklmnopqrstuvwxyz0123456789",
        }),
        arb.string({
          minLength: 0,
          maxLength: 63,
          alphabet: "abcdefghijklmnopqrstuvwxyz0123456789-",
        }),
      ),
      ([head, tail]) => `${head}${tail}`,
    );
    forAll(validCapArb, (name) => expect(CAPABILITY_NAME_RE.test(name)).toBe(true), {
      numRuns: 200,
      seed: 308,
    });

    const invalidCapArb = arb.oneOf(
      arb.constant(""),
      arb.map(arb.integer(65, 80), (n) => "a".repeat(n)),
      arb.map(validCapArb, (s) => `-${s.slice(0, 20)}`),
      arb.map(validCapArb, (s) => s.toUpperCase() + "A"),
      arb.map(validCapArb, (s) => `${s.slice(0, 10)}_bad`),
    );
    forAll(invalidCapArb, (bad) => expect(CAPABILITY_NAME_RE.test(bad)).toBe(false), {
      numRuns: 150,
      seed: 309,
    });
  });
});
