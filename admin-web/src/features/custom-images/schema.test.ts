import { describe, expect, it } from "vite-plus/test";

import {
  EMPTY_SPEC_FORM,
  fromSpec,
  type SpecFormValues,
  specFormSchema,
  toSpec,
} from "~/features/custom-images/schema";

const form = (over: Partial<SpecFormValues>): SpecFormValues => ({ ...EMPTY_SPEC_FORM, ...over });

function issues(v: SpecFormValues): Record<string, string> {
  const r = specFormSchema().safeParse(v);
  if (r.success) return {};
  return Object.fromEntries(r.error.issues.map((i) => [i.path.join("."), i.message]));
}

describe("toSpec / fromSpec", () => {
  it("omits empty sections and trims list lines", () => {
    expect(toSpec(EMPTY_SPEC_FORM)).toEqual({ version: 1 });
    expect(
      toSpec(
        form({
          apt: " postgresql-client \n\nopenjdk-21-jdk-headless\n",
          npm: "pnpm@9.15.0",
          env: [
            { name: "JAVA_HOME", value: "/usr/lib/jvm/java-21-openjdk-amd64" },
            { name: " ", value: "ignored" },
          ],
          files: [{ path: "/etc/pip.conf", mode: "", content: "[global]\n" }],
          run: [{ command: "  echo ok  " }, { command: "" }],
        }),
      ),
    ).toEqual({
      version: 1,
      apt: ["postgresql-client", "openjdk-21-jdk-headless"],
      npm: ["pnpm@9.15.0"],
      env: { JAVA_HOME: "/usr/lib/jvm/java-21-openjdk-amd64" },
      files: [{ path: "/etc/pip.conf", content: "[global]\n" }],
      run: ["echo ok"],
    });
  });

  it("round-trips a full spec", () => {
    const spec = {
      version: 1,
      apt: ["git"],
      npm: ["@scope/tool@1.0.0"],
      pip: ["poetry==1.8.3"],
      env: { FOO: "bar" },
      path_prepend: ["/opt/tools/bin"],
      files: [{ path: "/etc/x.conf", mode: "0600", content: "x" }],
      run: ["make install"],
    };
    expect(toSpec(fromSpec(spec))).toEqual(spec);
  });

  it("emits spec v2 with sorted providers when customized, including empty 0-provider base", () => {
    expect(toSpec(form({ providersMode: "custom", providers: ["codex", "claude-code"] }))).toEqual({
      version: 2,
      providers: ["claude-code", "codex"],
    });
    const baseSpec = { version: 2, providers: [] as ("codex" | "claude-code")[] };
    expect(toSpec(fromSpec(baseSpec))).toEqual({ version: 2, providers: [] });
    expect(toSpec(fromSpec({ version: 2 }))).toEqual({ version: 2 });
  });
});

describe("specFormSchema", () => {
  it("accepts a valid spec", () => {
    expect(
      issues(
        form({
          apt: "postgresql-client=15+248",
          npm: "pnpm@9.15.0",
          pip: "requests[socks]==2.32.3",
          pathPrepend: "/opt/tools/bin",
          env: [{ name: "PGCONNECT_TIMEOUT", value: "10" }],
          files: [{ path: "/etc/pip.conf", mode: "0644", content: "x" }],
        }),
      ),
    ).toEqual({});
  });

  it.each([
    ["apt", { apt: "Bad Name" }, "无效的包名：Bad Name"],
    ["npm", { npm: "pnpm\nlodash@4.17.21" }, "需要 name@version 格式：pnpm"],
    ["pip", { pip: "--index-url=x" }, "无效的 pip 包：--index-url=x"],
    ["pathPrepend", { pathPrepend: "relative/bin" }, "需要绝对路径：relative/bin"],
    ["apt", { apt: Array.from({ length: 101 }, (_, i) => `p${i}`).join("\n") }, "最多 100 项"],
  ] as const)("rejects invalid %s", (path, over, message) => {
    expect(issues(form(over))[path]).toBe(message);
  });

  it("checks environment names, duplicates, file paths and modes", () => {
    const got = issues(
      form({
        env: [
          { name: "lower", value: "" },
          { name: "FOO", value: "" },
          { name: "FOO", value: "" },
        ],
        files: [{ path: "etc/x", mode: "4755", content: "" }],
      }),
    );
    expect(got["env.0.name"]).toMatch(/大写字母/);
    expect(got["env.2.name"]).toBe("变量名重复");
    expect(got["files.0.path"]).toMatch(/绝对路径/);
    expect(got["files.0.mode"]).toMatch(/八进制/);
  });
});
