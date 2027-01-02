import fs from "node:fs";
import { createRequire } from "node:module";
import path from "node:path";
import { fileURLToPath } from "node:url";

import { OpenGentApiError } from "@opengent/sdk";
import * as tanstackQuery from "@tanstack/react-query";
import { act, fireEvent, render, screen, waitFor } from "@testing-library/react";
import * as React from "react";
import * as reactCompilerRuntime from "react/compiler-runtime";
import * as jsxRuntime from "react/jsx-runtime";
import ts from "typescript";
import { afterEach, describe, expect, it, vi } from "vite-plus/test";

import * as apiErrors from "~/api/errors";
import { toast } from "~/components/ui/toast";
import * as toastMod from "~/components/ui/toast";
import * as authSession from "~/features/auth/session";
import { advanceSessionEpoch } from "~/features/auth/session";
import { useApiMutation } from "~/hooks/useApiMutation";
import * as i18nMod from "~/i18n";
import { createTestQueryClient, renderWithQueryClient } from "~/test/render";

const ADMIN_WEB_DIR = path.resolve(path.dirname(fileURLToPath(import.meta.url)), "../..");

function compileHookModule(source: string, filename: string): string {
  const req = createRequire(path.join(ADMIN_WEB_DIR, "package.json"));
  const rolldownBabel = req.resolve("@rolldown/plugin-babel");
  const babelReq = createRequire(rolldownBabel);
  const { transformSync } = babelReq("@babel/core") as {
    transformSync: (code: string, opts: Record<string, unknown>) => { code?: string | null } | null;
  };
  const reactCompiler = req("babel-plugin-react-compiler");
  const res = transformSync(source, {
    filename,
    babelrc: false,
    configFile: false,
    parserOpts: { plugins: ["typescript", "jsx"] },
    plugins: [reactCompiler],
  });
  return ts.transpileModule(res?.code ?? "", {
    fileName: filename,
    compilerOptions: {
      jsx: ts.JsxEmit.ReactJSX,
      module: ts.ModuleKind.CommonJS,
      target: ts.ScriptTarget.ES2022,
      esModuleInterop: true,
    },
  }).outputText;
}

function evalCjs(code: string, deps: Record<string, unknown>) {
  const exports: Record<string, unknown> = {};
  const module = { exports };
  const localRequire = (id: string) => {
    if (id in deps) return deps[id];
    throw new Error(`Unexpected require: ${id}`);
  };
  const fn = new Function("require", "module", "exports", code);
  fn(localRequire, module, exports);
  return module.exports;
}

afterEach(() => {
  vi.restoreAllMocks();
});

describe("useApiMutation", () => {
  it("exposes the exact same property keys as TanStack useMutation", () => {
    const onProbe = vi.fn<(rawKeys: string[], wrappedKeys: string[]) => void>();

    function Probe() {
      const raw = tanstackQuery.useMutation({ mutationFn: async () => "ok" });
      const wrapped = useApiMutation({ mutationFn: async () => "ok" });
      onProbe(Object.keys(raw).sort(), Object.keys(wrapped).sort());
      return null;
    }

    renderWithQueryClient(<Probe />);
    expect(onProbe).toHaveBeenCalledTimes(1);
    const [rawKeys, wrappedKeys] = onProbe.mock.calls[0]!;
    expect(wrappedKeys).toEqual(rawKeys);
  });

  it("preserves return object identity across unrelated re-renders when compiled with React Compiler", () => {
    const hookSrc = fs.readFileSync(
      path.join(ADMIN_WEB_DIR, "src/hooks/useApiMutation.ts"),
      "utf8",
    );
    const compiledHook = evalCjs(compileHookModule(hookSrc, "useApiMutation.ts"), {
      "@tanstack/react-query": tanstackQuery,
      "~/api/errors": apiErrors,
      "~/components/ui/toast": toastMod,
      "~/features/auth/session": authSession,
      "~/i18n": i18nMod,
      "react/compiler-runtime": reactCompilerRuntime,
    }) as { useApiMutation: typeof useApiMutation };

    const observedRefs: unknown[] = [];
    const onChildRender = vi.fn();

    const MemoChild = React.memo(function MemoChild({ onTrigger }: { onTrigger: () => void }) {
      onChildRender();
      return (
        <button type="button" onClick={onTrigger}>
          Run
        </button>
      );
    });

    const callerSrc = `
      import { useState } from "react";
      import { useApiMutation } from "~/hooks/useApiMutation";
      import { MemoChild, recordRef } from "~/test/helpers";

      export function Caller() {
        const [text, setText] = useState("");
        const m = useApiMutation({
          mutationFn: async () => "done",
          invalidate: [["items"]],
        });
        recordRef(m);
        return (
          <div>
            <input aria-label="Search" value={text} onChange={(e) => setText(e.target.value)} />
            <MemoChild onTrigger={() => m.mutate()} />
          </div>
        );
      }
    `;
    const compiledCaller = evalCjs(compileHookModule(callerSrc, "Caller.tsx"), {
      react: React,
      "react/jsx-runtime": jsxRuntime,
      "react/compiler-runtime": reactCompilerRuntime,
      "~/hooks/useApiMutation": compiledHook,
      "~/test/helpers": {
        MemoChild,
        recordRef: (ref: unknown) => observedRefs.push(ref),
      },
    }) as { Caller: React.ComponentType };

    const client = createTestQueryClient();
    render(
      <tanstackQuery.QueryClientProvider client={client}>
        <compiledCaller.Caller />
      </tanstackQuery.QueryClientProvider>,
    );

    expect(observedRefs).toHaveLength(1);
    expect(onChildRender).toHaveBeenCalledTimes(1);

    const input = screen.getByLabelText("Search");
    for (const val of ["a", "ab", "abc", "abcd"]) {
      act(() => {
        fireEvent.change(input, { target: { value: val } });
      });
    }

    expect(observedRefs).toHaveLength(5);
    for (const ref of observedRefs) {
      expect(ref).toBe(observedRefs[0]);
    }
    expect(onChildRender).toHaveBeenCalledTimes(1);
  });

  it("awaits query invalidation by default so isPending, toast, and onSuccess wait for active refetches", async () => {
    const toastSpy = vi.spyOn(toast, "add");
    const onSuccess = vi.fn();
    let resolveRefetch!: (value: string) => void;

    function Harness() {
      tanstackQuery.useQuery({
        queryKey: ["default-blocking-items"],
        queryFn: () =>
          new Promise<string>((resolve) => {
            resolveRefetch = resolve;
          }),
        initialData: "initial",
        staleTime: 60_000,
      });
      const save = useApiMutation({
        mutationFn: async () => "saved",
        invalidate: [["default-blocking-items"]],
        success: "Saved!",
        onSuccess,
      });
      return (
        <div>
          <span data-testid="pending">{String(save.isPending)}</span>
          <button type="button" onClick={() => save.mutate()}>
            Save
          </button>
        </div>
      );
    }

    const { queryClient } = renderWithQueryClient(<Harness />);
    fireEvent.click(screen.getByRole("button", { name: "Save" }));

    await waitFor(() => expect(resolveRefetch).toBeTypeOf("function"));
    expect(queryClient.getQueryState(["default-blocking-items"])?.isInvalidated).toBe(true);
    expect(onSuccess).not.toHaveBeenCalled();
    expect(toastSpy).not.toHaveBeenCalled();
    expect(screen.getByTestId("pending")).toHaveTextContent("true");

    resolveRefetch("fresh");
    await waitFor(() => expect(onSuccess).toHaveBeenCalledWith("saved", undefined));
    expect(toastSpy).toHaveBeenCalledWith({ type: "success", title: "Saved!" });
    expect(screen.getByTestId("pending")).toHaveTextContent("false");
    expect(queryClient.getQueryData(["default-blocking-items"])).toBe("fresh");
  });

  it("supports opt-in non-blocking invalidation (awaitInvalidation: false) and swallows rejected background refetches", async () => {
    const toastSpy = vi.spyOn(toast, "add");
    const onSuccess = vi.fn();
    let rejectRefetch!: (err: Error) => void;
    const refetchStarted = vi.fn();
    const unhandled = vi.fn();
    process.on("unhandledRejection", unhandled);

    try {
      function Harness() {
        tanstackQuery.useQuery({
          queryKey: ["opt-in-nonblocking-items"],
          queryFn: () => {
            refetchStarted();
            return new Promise<string>((_resolve, reject) => {
              rejectRefetch = reject;
            });
          },
          initialData: "initial",
          staleTime: 60_000,
        });
        const save = useApiMutation({
          mutationFn: async () => "saved",
          invalidate: [["opt-in-nonblocking-items"]],
          awaitInvalidation: false,
          success: "Saved fast!",
          onSuccess,
        });
        return (
          <div>
            <span data-testid="pending">{String(save.isPending)}</span>
            <button type="button" onClick={() => save.mutate()}>
              Save
            </button>
          </div>
        );
      }

      const { queryClient } = renderWithQueryClient(<Harness />);
      fireEvent.click(screen.getByRole("button", { name: "Save" }));

      await waitFor(() => expect(onSuccess).toHaveBeenCalledWith("saved", undefined));
      expect(screen.getByTestId("pending")).toHaveTextContent("false");
      expect(toastSpy).toHaveBeenCalledWith({ type: "success", title: "Saved fast!" });
      expect(queryClient.getQueryState(["opt-in-nonblocking-items"])?.isInvalidated).toBe(true);
      expect(refetchStarted).toHaveBeenCalledTimes(1);

      rejectRefetch(new Error("refetch tcp reset"));
      await act(async () => {
        await new Promise((r) => setTimeout(r, 20));
      });
      expect(unhandled).not.toHaveBeenCalled();
    } finally {
      process.off("unhandledRejection", unhandled);
    }
  });

  it("suppresses stale onSuccess across session epoch changes for both awaited and non-blocking modes and respects toastError: false", async () => {
    const toastSpy = vi.spyOn(toast, "add");
    const onSuccess = vi.fn();
    let resolveWrite!: (value: string) => void;
    let resolveRefetch!: (value: string) => void;

    function Harness({
      toastError,
      awaitInvalidation,
    }: {
      toastError?: boolean;
      awaitInvalidation?: boolean;
    }) {
      tanstackQuery.useQuery({
        queryKey: ["epoch-guarded-list"],
        queryFn: () =>
          new Promise<string>((resolve) => {
            resolveRefetch = resolve;
          }),
        initialData: "v1",
        staleTime: 60_000,
      });
      const m = useApiMutation({
        mutationFn: (mode: "succeed" | "fast-succeed" | "fail") => {
          if (mode === "fail") {
            return Promise.reject(
              new OpenGentApiError(500, "INTERNAL", "boom", undefined, "req_123"),
            );
          }
          if (mode === "fast-succeed") return Promise.resolve("ok-fast");
          return new Promise<string>((resolve) => {
            resolveWrite = resolve;
          });
        },
        invalidate: [["epoch-guarded-list"]],
        awaitInvalidation,
        success: "Done",
        toastError,
        onSuccess,
      });
      return (
        <>
          <button type="button" onClick={() => m.mutate("succeed")}>
            Succeed
          </button>
          <button type="button" onClick={() => m.mutate("fast-succeed")}>
            FastSucceed
          </button>
          <button type="button" onClick={() => m.mutate("fail")}>
            Fail
          </button>
        </>
      );
    }

    const { rerender } = renderWithQueryClient(<Harness awaitInvalidation={false} />);
    fireEvent.click(screen.getByRole("button", { name: "Succeed" }));
    await waitFor(() => expect(resolveWrite).toBeTypeOf("function"));
    advanceSessionEpoch();
    resolveWrite("ok");
    await act(async () => {
      await Promise.resolve();
    });
    expect(onSuccess).not.toHaveBeenCalled();
    expect(toastSpy).not.toHaveBeenCalled();

    rerender(<Harness awaitInvalidation={true} />);
    fireEvent.click(screen.getByRole("button", { name: "FastSucceed" }));
    await waitFor(() => expect(resolveRefetch).toBeTypeOf("function"));
    advanceSessionEpoch();
    resolveRefetch("v2");
    await act(async () => {
      await new Promise((r) => setTimeout(r, 20));
    });
    expect(onSuccess).not.toHaveBeenCalled();
    expect(toastSpy).not.toHaveBeenCalled();

    fireEvent.click(screen.getByRole("button", { name: "Fail" }));
    await waitFor(() =>
      expect(toastSpy).toHaveBeenCalledWith(expect.objectContaining({ type: "error" })),
    );

    toastSpy.mockClear();
    rerender(<Harness toastError={false} />);
    fireEvent.click(screen.getByRole("button", { name: "Fail" }));
    await act(async () => {
      await new Promise((r) => setTimeout(r, 20));
    });
    expect(toastSpy).not.toHaveBeenCalled();
  });
});
