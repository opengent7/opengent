import { describe, expect, it } from "vite-plus/test";
import { z } from "zod";

import "~/lib/zodCsp";

describe("Zod CSP configuration", () => {
  it("parses object schemas without probing the Function constructor", () => {
    const original = Object.getOwnPropertyDescriptor(globalThis, "Function");
    let calls = 0;
    Object.defineProperty(globalThis, "Function", {
      configurable: true,
      value: () => {
        calls += 1;
        throw new EvalError("unsafe-eval blocked by CSP");
      },
    });

    try {
      expect(z.object({ name: z.string() }).parse({ name: "OpenGent" })).toEqual({
        name: "OpenGent",
      });
      expect(calls).toBe(0);
    } finally {
      if (original) Object.defineProperty(globalThis, "Function", original);
    }
  });
});
