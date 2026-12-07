import { afterEach, describe, expect, it } from "vite-plus/test";

import { prevOf, rememberPrev, useCursorPage } from "~/hooks/useCursorPage";
import { arb, type Command, forAll, runCommands } from "~/test/proptest";

const CURSOR_PARAM_NAMES = [
  "cursor",
  "req_cursor",
  "bc_cursor",
  "llm_cursor",
  "mcp_cursor",
  "page_token",
] as const;

type FilterState = {
  path: string;
  state?: string;
  project?: string;
};

function canonicalScopeKey(f: FilterState): string {
  const entries: [string, string][] = [];
  if (f.project !== undefined) entries.push(["project", f.project]);
  if (f.state !== undefined) entries.push(["state", f.state]);
  const qs = new URLSearchParams(entries).toString();
  return qs ? `${f.path}?${qs}` : f.path;
}

function setBrowserUrl(
  f: FilterState,
  cursor: string | undefined,
  cursorParam: (typeof CURSOR_PARAM_NAMES)[number],
  reverseFilterOrder: boolean,
) {
  const entries: [string, string][] = [];
  if (f.state !== undefined) entries.push(["state", f.state]);
  if (f.project !== undefined) entries.push(["project", f.project]);
  if (reverseFilterOrder) entries.reverse();
  if (cursor !== undefined) entries.push([cursorParam, cursor]);
  const qs = new URLSearchParams(entries).toString();
  window.history.replaceState(null, "", qs ? `${f.path}?${qs}` : f.path);
}

const filterArb: ReturnType<typeof arb.record<FilterState>> = arb.record({
  path: arb.constantFrom("/acme/instances", "/acme/audit", "/acme/usage"),
  state: arb.option(arb.constantFrom("running", "stopped", "failed"), 0.4),
  project: arb.option(arb.constantFrom("prj_a", "prj_b"), 0.5),
});

const tokenArb = arb.constantFrom("tok_1", "tok_2", "tok_3", "tok_4", "tok_5", "tok_6");
const cursorParamArb = arb.constantFrom(...CURSOR_PARAM_NAMES);

afterEach(() => {
  sessionStorage.clear();
  window.history.replaceState(null, "", "/");
});

describe("useCursorPage property tests (F10)", () => {
  it("random sequences of next / prev / placeholder-next / filter-switch / URL-roundtrip preserve filter isolation and cursor stack invariants", () => {
    type Model = {
      filter: FilterState;
      cursor: string | undefined;
      cursorParam: (typeof CURSOR_PARAM_NAMES)[number];
      reverseOrder: boolean;
      // Mirrors sessionStorage prev map per canonical filter scope: scopeKey -> (token -> prevToken | "")
      historyByScope: Map<string, Map<string, string>>;
    };
    type Real = {
      cursor: string | undefined;
    };

    const syncUrl = (model: Model) => {
      setBrowserUrl(model.filter, model.cursor, model.cursorParam, model.reverseOrder);
    };

    const cmdArb: ReturnType<typeof arb.oneOf<Command<Model, Real>>> = arb.oneOf(
      // Advance to next page token
      arb.map(arb.tuple(tokenArb, cursorParamArb), ([nextToken, paramName]) => ({
        name: `next(${nextToken})`,
        run(model: Model, real: Real) {
          syncUrl(model);
          const page = useCursorPage(
            real.cursor,
            (c) => {
              real.cursor = c;
            },
            nextToken,
            false,
          );
          if (nextToken === model.cursor) {
            // Self-referential next token must be disabled and a no-op.
            expect(page.hasNext).toBe(false);
            page.onNext();
            expect(real.cursor).toBe(model.cursor);
            return;
          }
          expect(page.hasNext).toBe(true);
          page.onNext();
          expect(real.cursor).toBe(nextToken);

          const scopeKey = canonicalScopeKey(model.filter);
          let scopeMap = model.historyByScope.get(scopeKey);
          if (!scopeMap) {
            scopeMap = new Map();
            model.historyByScope.set(scopeKey, scopeMap);
          }
          scopeMap.set(nextToken, model.cursor ?? "");
          model.cursor = nextToken;
          model.cursorParam = paramName;
          syncUrl(model);
        },
      })),

      // Clicking Next while keepPreviousData holds stale placeholder data is always blocked
      arb.map(tokenArb, (staleNext) => ({
        name: `nextPlaceholder(${staleNext})`,
        run(model: Model, real: Real) {
          syncUrl(model);
          const page = useCursorPage(
            real.cursor,
            (c) => {
              real.cursor = c;
            },
            staleNext,
            true,
          );
          expect(page.hasNext).toBe(false);
          const before = real.cursor;
          page.onNext();
          expect(real.cursor).toBe(before);
        },
      })),

      // Step backward via onPrev
      arb.constant<Command<Model, Real>>({
        name: "prev",
        run(model, real) {
          syncUrl(model);
          const page = useCursorPage(
            real.cursor,
            (c) => {
              real.cursor = c;
            },
            undefined,
            false,
          );
          expect(page.hasPrev).toBe(model.cursor !== undefined);
          page.onPrev();
          if (model.cursor === undefined) {
            expect(real.cursor).toBeUndefined();
          } else {
            const scopeKey = canonicalScopeKey(model.filter);
            const rawPrev = model.historyByScope.get(scopeKey)?.get(model.cursor);
            const expected =
              rawPrev === undefined || rawPrev === "" || rawPrev === model.cursor
                ? undefined
                : rawPrev;
            expect(real.cursor).toBe(expected);
            // Invariant: onPrev must NEVER loop back to the current cursor.
            expect(real.cursor).not.toBe(model.cursor);
            model.cursor = expected;
          }
          syncUrl(model);
        },
      }),

      // Switch filter view (resetting cursor to first page, matching UI filter change)
      arb.map(arb.tuple(filterArb, arb.boolean()), ([nextFilter, reverseOrder]) => ({
        name: `changeFilter(${canonicalScopeKey(nextFilter)})`,
        run(model: Model, real: Real) {
          model.filter = nextFilter;
          model.reverseOrder = reverseOrder;
          model.cursor = undefined;
          real.cursor = undefined;
          syncUrl(model);
        },
      })),

      // URL roundtrip: permute filter query param order & swap cursor param name, then verify prevOf matches model
      arb.map(arb.tuple(cursorParamArb, arb.boolean()), ([paramName, reverseOrder]) => ({
        name: `urlRoundtrip(${paramName},${reverseOrder ? "rev" : "fwd"})`,
        run(model: Model, real: Real) {
          model.cursorParam = paramName;
          model.reverseOrder = reverseOrder;
          syncUrl(model);
          if (real.cursor !== undefined) {
            const scopeKey = canonicalScopeKey(model.filter);
            const rawPrev = model.historyByScope.get(scopeKey)?.get(real.cursor);
            const expected =
              rawPrev === undefined || rawPrev === "" || rawPrev === real.cursor
                ? undefined
                : rawPrev;
            expect(prevOf(real.cursor)).toBe(expected);
          }
        },
      })),

      // Jump to an arbitrary filter+cursor (simulating opening a shared link or switching back to another tab)
      arb.map(arb.tuple(filterArb, tokenArb), ([targetFilter, targetCursor]) => ({
        name: `jumpTo(${canonicalScopeKey(targetFilter)}#${targetCursor})`,
        run(model: Model, real: Real) {
          model.filter = targetFilter;
          model.cursor = targetCursor;
          real.cursor = targetCursor;
          syncUrl(model);
          const page = useCursorPage(real.cursor, () => {}, undefined, false);
          expect(page.hasPrev).toBe(true);
        },
      })),
    );

    runCommands(cmdArb, {
      numRuns: 150,
      minLength: 4,
      maxLength: 30,
      seed: 401,
      setup: () => {
        sessionStorage.clear();
        const initial: FilterState = { path: "/acme/instances" };
        setBrowserUrl(initial, undefined, "cursor", false);
        return {
          model: {
            filter: initial,
            cursor: undefined,
            cursorParam: "cursor" as const,
            reverseOrder: false,
            historyByScope: new Map(),
          },
          real: { cursor: undefined },
        };
      },
      teardown: () => {
        sessionStorage.clear();
        window.history.replaceState(null, "", "/");
      },
    });
  });

  it("object scope key-order invariance, filter isolation, and no self-reference invariant", () => {
    const scopeFieldArb = arb.string({ minLength: 1, maxLength: 8, alphabet: "abcdef012345" });
    forAll(
      arb.tuple(scopeFieldArb, scopeFieldArb, tokenArb, arb.option(tokenArb, 0.3)),
      ([a, b, token, prev]) => {
        sessionStorage.clear();
        const scope1 = { tenant: a, state: b, extra: undefined };
        const scope2 = { state: b, tenant: a };

        rememberPrev(token, prev, scope1);
        if (prev === token) {
          // Self-reference is ignored
          expect(prevOf(token, scope2)).toBeUndefined();
        } else {
          // Key order and undefined properties normalize identically
          expect(prevOf(token, scope2)).toBe(prev);
        }
        // Distinct filter scope never sees another scope's link
        expect(prevOf(token, { tenant: a, state: `${b}_other` })).toBeUndefined();
      },
      { numRuns: 200, seed: 402 },
    );
  });

  it("caps sessionStorage history at 200 entries with LRU retention of recent entries", () => {
    forAll(
      arb.integer(205, 240),
      (count) => {
        sessionStorage.clear();
        const scope = { list: "lru" };
        for (let i = 1; i <= count; i++) {
          rememberPrev(`tok_${i}`, i === 1 ? undefined : `tok_${i - 1}`, scope);
        }
        const stored = JSON.parse(sessionStorage.getItem("opengent.cursorPrev") ?? "{}") as Record<
          string,
          string
        >;
        expect(Object.keys(stored).length).toBeLessThanOrEqual(200);
        // Most recent entries survive; oldest evicted.
        expect(prevOf(`tok_${count}`, scope)).toBe(`tok_${count - 1}`);
        expect(prevOf("tok_2", scope)).toBeUndefined();
      },
      { numRuns: 20, seed: 403 },
    );
  });
});
