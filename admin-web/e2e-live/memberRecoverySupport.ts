import { randomUUID } from "node:crypto";
import { readFileSync } from "node:fs";

import { expect, type BrowserContext, type Locator, type Page } from "@playwright/test";

/* eslint-disable no-await-in-loop -- Pagination, provider mutations, and quota cleanup depend on the preceding response. */

type Role = "member" | "admin";
export type RecoveryState = {
  member_email: string;
  member_password: string;
  admin_email: string;
  admin_password: string;
  tenant: string;
  project: string;
};
export type ModelProvider = {
  type: "openai" | "anthropic";
  name: string;
  base_url: string;
  api_key: string;
  models: string[];
};
type Instance = { id: string; name: string; project_id: string; state: string };
type Token = { access_token: string; refresh_token: string; expires_in: number; expiresAt: number };
type Operation = { id: string; status: string; error_code?: string };
type InstanceOperation = { instance: Instance; operation: Operation };
type Session = { id: string; current: boolean };

class PlatformError extends Error {
  constructor(
    readonly status: number,
    method: string,
    path: string,
  ) {
    super(`Platform ${method} ${path.split("?")[0]} returned HTTP ${status}`);
  }
}

// external: V8 JSON.parse errors can quote raw input, so redact them before Playwright builds a report.
export function readPrivateJSON(path: string): unknown {
  try {
    return JSON.parse(readFileSync(path, "utf8")) as unknown;
  } catch {
    throw new Error("Cannot read private E2E JSON file (contents intentionally omitted)");
  }
}

export function readProviders(): ModelProvider[] {
  if (!process.env.E2E_MODEL_PROVIDERS) return [];
  const value = readPrivateJSON(process.env.E2E_MODEL_PROVIDERS);
  const valid =
    Array.isArray(value) &&
    value.length > 0 &&
    value.every((item: unknown) => {
      if (!item || typeof item !== "object") return false;
      const p = item as Record<string, unknown>;
      if (p.type !== "openai" && p.type !== "anthropic") return false;
      if (![p.name, p.base_url, p.api_key].every((v) => typeof v === "string" && v.length > 0))
        return false;
      try {
        const url = new URL(p.base_url as string);
        if (
          !/^https?:$/.test(url.protocol) ||
          url.username ||
          url.password ||
          url.search ||
          url.hash
        )
          return false;
      } catch {
        return false;
      }
      return (
        Array.isArray(p.models) &&
        p.models.length > 0 &&
        p.models.every((m: unknown) => typeof m === "string" && /^[\w./:-]+$/.test(m))
      );
    });
  if (
    !valid ||
    new Set((value as ModelProvider[]).map((p) => p.type)).size !==
      (value as ModelProvider[]).length
  )
    throw new Error(
      "Invalid E2E_MODEL_PROVIDERS: expected a nonempty array of type, name, base_url, api_key, and model slugs (values omitted)",
    );
  return value as ModelProvider[];
}

// external: Playwright APIRequestContext records request bodies and headers in traces, so use native fetch.
export class RecoveryAPI {
  private readonly tokens = new Map<Role, Token>();
  private readonly authenticating = new Map<Role, Promise<Token>>();
  private readonly ownedInstances = new Set<string>();
  constructor(
    private readonly origin: string,
    private readonly state: RecoveryState,
  ) {}

  private async request(path: string, method: string, body?: unknown, token?: string) {
    let response: Response;
    try {
      response = await fetch(`${this.origin}/api/v1${path}`, {
        method,
        headers: {
          "Content-Type": "application/json",
          "X-OpenGent-Tenant": this.state.tenant,
          ...(token ? { Authorization: `Bearer ${token}` } : {}),
        },
        ...(body === undefined ? {} : { body: JSON.stringify(body) }),
        signal: AbortSignal.timeout(30_000),
      });
    } catch {
      throw new Error(`Platform ${method} request failed (request details omitted)`);
    }
    return response;
  }

  private async authenticate(role: Role): Promise<Token> {
    const previous = this.tokens.get(role);
    let response = previous
      ? await this.request("/auth/refresh", "POST", { refresh_token: previous.refresh_token })
      : undefined;
    if (response && !response.ok) {
      throw new PlatformError(response.status, "POST", "/auth/refresh");
    }
    if (!response) {
      response = await this.request("/auth/login", "POST", {
        email: role === "member" ? this.state.member_email : this.state.admin_email,
        password: role === "member" ? this.state.member_password : this.state.admin_password,
        refresh_token_delivery: "body",
      });
      if (!response.ok) throw new PlatformError(response.status, "POST", "/auth/login");
    }
    const token = await this.json<Token>(response);
    if (typeof token.access_token !== "string" || typeof token.refresh_token !== "string")
      throw new Error("Platform authentication response is incomplete (values omitted)");
    token.expiresAt = Date.now() + (token.expires_in ?? 900) * 1000;
    this.tokens.set(role, token);
    return token;
  }

  private async token(role: Role, refresh = false): Promise<string> {
    const cached = this.tokens.get(role);
    if (!refresh && cached && cached.expiresAt >= Date.now() + 30_000) return cached.access_token;
    let pending = this.authenticating.get(role);
    if (!pending) {
      pending = this.authenticate(role).finally(() => this.authenticating.delete(role));
      this.authenticating.set(role, pending);
    }
    return (await pending).access_token;
  }

  private async authorized(path: string, method: string, body: unknown, role: Role) {
    let response = await this.request(path, method, body, await this.token(role));
    if (response.status === 401) {
      response = await this.request(path, method, body, await this.token(role, true));
    }
    if (!response.ok && response.status !== 404)
      throw new PlatformError(response.status, method, path);
    return response;
  }

  async upload<T>(
    path: string,
    contentType: string,
    body: Uint8Array,
    role: Role = "admin",
  ): Promise<T> {
    const send = async (refresh: boolean) => {
      try {
        return await fetch(`${this.origin}/api/v1${path}`, {
          method: "POST",
          headers: {
            "Content-Type": contentType,
            "X-OpenGent-Tenant": this.state.tenant,
            Authorization: `Bearer ${await this.token(role, refresh)}`,
          },
          body: new Blob([new Uint8Array(body)], { type: contentType }),
          signal: AbortSignal.timeout(30_000),
        });
      } catch {
        throw new Error("Platform upload failed (request details omitted)");
      }
    };
    let response = await send(false);
    if (response.status === 401) response = await send(true);
    if (!response.ok) throw new PlatformError(response.status, "POST", path);
    return this.json<T>(response);
  }

  async call<T>(path: string, method = "GET", body?: unknown, role: Role = "member"): Promise<T> {
    const response = await this.authorized(path, method, body, role);
    if (response.status === 404)
      throw new Error(`Platform resource not found: ${path.split("?")[0]}`);
    if (response.status === 204) return undefined as T;
    return this.json<T>(response);
  }

  private async json<T>(response: Response): Promise<T> {
    try {
      return (await response.json()) as T;
    } catch {
      throw new Error("Invalid platform JSON response (contents omitted)");
    }
  }

  get accessTokenLifetimeSeconds(): number {
    return this.tokens.get("member")?.expires_in ?? 900;
  }

  async instances(): Promise<Instance[]> {
    const items: Instance[] = [];
    let cursor = "";
    do {
      const result = await this.call<{ items: Instance[]; next_page_token?: string }>(
        `/instances?page_size=100${cursor ? `&page_token=${encodeURIComponent(cursor)}` : ""}`,
      );
      items.push(...result.items);
      cursor = result.next_page_token ?? "";
    } while (cursor);
    return items;
  }

  async waitState(id: string, state: string) {
    await expect
      .poll(async () => (await this.call<Instance>(`/instances/${id}`)).state, {
        timeout: 240_000,
        intervals: [1000, 2000],
      })
      .toBe(state);
  }

  async waitOperation(operation: Operation, role: Role = "member") {
    let current = operation;
    await expect
      .poll(
        async () => {
          current = await this.call<Operation>(
            `/operations/${operation.id}`,
            "GET",
            undefined,
            role,
          );
          return current.status;
        },
        { timeout: 180_000, intervals: [500, 1000, 2000] },
      )
      .toMatch(/^(succeeded|failed|cancelled)$/);
    expect(
      current.status,
      `Operation ${operation.id} (${current.error_code ?? "no error code"})`,
    ).toBe("succeeded");
  }

  async action(id: string, action: "hibernate" | "restart") {
    const result = await this.call<InstanceOperation>(`/instances/${id}:${action}`, "POST");
    await this.waitOperation(result.operation);
  }

  async sessions(): Promise<Session[]> {
    return (await this.call<{ items: Session[] }>("/me/sessions")).items;
  }

  registerInstance(id: string) {
    this.ownedInstances.add(id);
  }

  async purgeOwnedInstances() {
    for (const id of this.ownedInstances) await this.purge(id);
  }

  async purge(id: string) {
    if (!this.ownedInstances.has(id))
      throw new Error("Refusing to purge an instance not created by this test run");
    const existing = await this.authorized(`/instances/${id}`, "GET", undefined, "admin");
    if (existing.status === 404) return;
    const instance = await this.json<Instance>(existing);
    if (
      instance.project_id !== this.state.project ||
      !/^e2e-m3-(?:recovery-)?\d+$/.test(instance.name)
    )
      throw new Error("Refusing to purge an instance not created by the M3 suite");
    let result: InstanceOperation | undefined;
    await expect
      .poll(
        async () => {
          try {
            const response = await this.authorized(
              `/instances/${id}?force=true`,
              "DELETE",
              undefined,
              "admin",
            );
            if (response.status === 404) return true;
            result = await this.json<InstanceOperation>(response);
            return true;
          } catch (error) {
            if (error instanceof PlatformError && error.status === 409) return false;
            throw error;
          }
        },
        { timeout: 240_000, intervals: [1000, 2000] },
      )
      .toBe(true);
    if (result) await this.waitOperation(result.operation, "admin");
    await expect
      .poll(
        async () => {
          const response = await this.authorized(`/instances/${id}`, "GET", undefined, "admin");
          return response.status === 404
            ? "not_found"
            : (await this.json<Instance>(response)).state;
        },
        { timeout: 240_000, intervals: [1000, 2000] },
      )
      .toBe("not_found");
  }

  async configureProviders(providers: ModelProvider[]) {
    if (!providers.length) return;
    const tenant = await this.call<{ security_policy: Record<string, unknown> }>(
      `/tenants/${this.state.tenant}`,
      "GET",
      undefined,
      "admin",
    );
    if (tenant.security_policy.instance_model_gateway !== false) {
      await this.call(
        `/tenants/${this.state.tenant}/security-policy`,
        "PUT",
        { ...tenant.security_policy, instance_model_gateway: false },
        "admin",
      );
    }
    const { items } = await this.call<{
      items: { id: string; name: string; type: string; base_url: string }[];
    }>("/model-providers", "GET", undefined, "admin");
    for (const provider of providers) {
      const existing = items.find((p) => p.type === provider.type);
      const payload = {
        ...(existing ? {} : { type: provider.type }),
        name: provider.name,
        base_url: provider.base_url,
        api_key: provider.api_key,
        allowed_project_ids: [],
        models: provider.models.map((slug) => ({ slug, name: slug })),
      };
      await this.call(
        existing ? `/model-providers/${existing.id}` : "/model-providers",
        existing ? "PATCH" : "POST",
        payload,
        "admin",
      );
    }
    for (const fake of items.filter(
      (p) =>
        p.base_url === "https://llm.e2e.invalid" &&
        p.name === "E2E" &&
        !providers.some((provider) => provider.type === p.type),
    )) {
      await this.call(`/model-providers/${fake.id}`, "DELETE", undefined, "admin");
    }
  }

  async makeRoom() {
    const countsAsRunning = new Set([
      "pending",
      "provisioning",
      "starting",
      "running",
      "waking",
      "restarting",
      "hibernating",
      "stopping",
      "snapshotting",
      "rebuilding",
    ]);
    const hasRoom = (items: Instance[]) =>
      items.filter((i) => i.state !== "deleting" && i.state !== "purged").length < 3 &&
      items.filter((i) => countsAsRunning.has(i.state)).length < 2;
    const remaining = await this.instances();
    if (!hasRoom(remaining)) {
      throw new Error(
        "Member quota has no room for the recovery instance; hibernate or purge unrelated instances before running E2E",
      );
    }
  }
}

export const composer = (page: Page) => page.locator('[contenteditable="true"]').first();
export const instanceRow = (page: Page, id: string) => page.locator(`[data-instance-id="${id}"]`);
export const accountButton = (page: Page, email: string) =>
  page.getByRole("button", { name: email, exact: true });
export const signInHeading = (page: Page) => page.getByRole("heading", { name: "登录 OpenGent" });
export const busy = (page: Page) => page.getByText(/Working for|Thinking/).first();
export const disconnected = (page: Page) =>
  page.getByText(/is (?:offline|reconnecting)|正在重连|连接已断开/i).first();

export async function waitVisible(locator: Locator, timeout: number): Promise<boolean> {
  return locator.waitFor({ state: "visible", timeout }).then(
    () => true,
    () => false,
  );
}

export async function openCloudPopover(page: Page, email: string) {
  const popup = page.locator("[data-slot=popover-popup]");
  if (await popup.isVisible().catch(() => false)) return popup;
  const trigger = accountButton(page, email);
  await expect(trigger).toBeVisible({ timeout: 60_000 });
  const capsule = page.locator("[data-opengent-cloud-capsule]");
  await expect
    .poll(
      async () => {
        if (await popup.isVisible().catch(() => false)) return true;
        if (await capsule.isVisible().catch(() => false)) {
          await capsule.click();
          return await waitVisible(popup, 5_000);
        }
        if ((await trigger.getAttribute("aria-expanded")) === "true") {
          await page.keyboard.press("Escape");
          await page.waitForTimeout(200);
        }
        await trigger.click();
        if (await waitVisible(capsule, 1_500)) {
          await capsule.click();
          return await waitVisible(popup, 5_000);
        }
        return false;
      },
      { timeout: 60_000, intervals: [500, 1_000, 1_500] },
    )
    .toBe(true);
  await expect(popup).toBeVisible({ timeout: 30_000 });
  return popup;
}

export function cloudPopoverRow(popover: ReturnType<Page["locator"]>, instanceName: string) {
  return popover
    .locator("div.flex.items-center.justify-between")
    .filter({ has: popover.page().getByText(instanceName, { exact: true }) })
    .first();
}

export async function confirmSignOut(page: Page, email: string) {
  await accountButton(page, email).click();
  await page.getByRole("menuitem", { name: "退出登录" }).click();
  const confirmDialog = page.locator("[data-slot=alert-dialog-popup]");
  if (await waitVisible(confirmDialog, 5_000)) {
    await confirmDialog.getByRole("button", { name: "退出登录", exact: true }).click();
  }
}

export async function closeClientPage(page: Page) {
  if (page.isClosed()) return;
  const closed = page.waitForEvent("close", { timeout: 30_000 });
  await page.close({ runBeforeUnload: true });
  await closed;
}

export async function submitSignIn(page: Page, state: RecoveryState) {
  await expect(signInHeading(page)).toBeVisible({ timeout: 60_000 });
  await expect
    .poll(
      async () => {
        if (
          await accountButton(page, state.member_email)
            .isVisible()
            .catch(() => false)
        ) {
          return true;
        }
        if (
          !(await signInHeading(page)
            .isVisible()
            .catch(() => false))
        )
          return false;
        const email = page.getByLabel("邮箱");
        const password = page.getByLabel("密码");
        if ((await email.inputValue().catch(() => "")) !== state.member_email) {
          await email.fill(state.member_email).catch(() => {});
        }
        if ((await password.inputValue().catch(() => "")) !== state.member_password) {
          await password.fill(state.member_password).catch(() => {});
        }
        if (
          (await email.inputValue().catch(() => "")) === state.member_email &&
          (await password.inputValue().catch(() => "")) === state.member_password
        ) {
          await page
            .getByRole("button", { name: "登录", exact: true })
            .click()
            .catch(() => {});
        }
        return await waitVisible(accountButton(page, state.member_email), 5_000);
      },
      { timeout: 60_000, intervals: [500, 1_000] },
    )
    .toBe(true);
}

export async function signIn(context: BrowserContext, state: RecoveryState) {
  const page = await context.newPage();
  await page.goto("/");
  await submitSignIn(page, state);
  return page;
}

export async function enter(page: Page, id: string, options: { name: string; email: string }) {
  const legacyRow = instanceRow(page, id);
  if (await legacyRow.isVisible().catch(() => false)) {
    await legacyRow.click();
  } else {
    const popover = await openCloudPopover(page, options.email);
    const row = cloudPopoverRow(popover, options.name);
    await expect(row).toBeVisible({ timeout: 60_000 });
    const actionBtn = row.getByRole("button", { name: /^(打开|唤醒|启动|Open|Wake|Start)$/ });
    await expect(actionBtn).toBeVisible({ timeout: 60_000 });
    await actionBtn.click();
  }
  await expect(
    composer(page)
      .or(page.getByRole("button", { name: /^(Start without a project|不关联项目开始)$/ }))
      .first(),
  ).toBeVisible({ timeout: 180_000 });
}

export async function openAddProject(page: Page) {
  const direct = page.getByRole("button", { name: /^(Add project|添加项目)$/ }).first();
  if (await direct.isVisible().catch(() => false)) {
    await direct.click();
    return;
  }
  const nav = page.getByRole("navigation", { name: /^(会话|Threads)$/ }).first();
  const scopeTrigger = nav.getByRole("combobox").nth(1);
  await expect(scopeTrigger).toBeVisible({ timeout: 30_000 });
  await scopeTrigger.click();
  const addOption = page.getByRole("option", { name: /^(Add project|添加项目)$/ }).first();
  await expect(addOption).toBeVisible({ timeout: 15_000 });
  await addOption.click();
}

export async function newWorkspace(page: Page, environmentName?: string) {
  const name = `recovery-${randomUUID().slice(0, 8)}`;
  await openAddProject(page);
  const dialog = page.getByRole("dialog", { name: /^(Command palette|命令面板)$/ });
  if (environmentName) {
    const envOption = dialog.getByRole("option").filter({ hasText: environmentName }).first();
    if (await waitVisible(envOption, 3_000)) {
      await envOption.click();
    }
  }
  await page.getByText("新建工作区", { exact: true }).click();
  await dialog.getByPlaceholder(/^(Project name|项目名称)$/).fill(name);
  const create = dialog.getByRole("button", { name: /^(Create \(Enter\)|创建(?:\s*\(Enter\))?)$/ });
  await expect(create).toBeEnabled({ timeout: 30_000 });
  await create.click();
  try {
    await expect(dialog).toBeHidden({ timeout: 60_000 });
  } catch (error) {
    const shown = (await dialog.innerText().catch(() => "")).replace(/\s+/g, " ").slice(0, 300);
    throw new Error(`New workspace dialog stayed open: ${shown}`, { cause: error });
  }
  if (!(await composer(page).isVisible())) {
    const newThread = page
      .getByRole("button", { name: new RegExp(`(?:New thread in |新建会话).*${name}|^${name}`) })
      .first();
    if (await newThread.isVisible().catch(() => false)) await newThread.click();
  }
  await expect(composer(page)).toBeVisible({ timeout: 30_000 });
  return name;
}

export type AgentInstance = "claudeAgent" | "codex";

export function agentFor(type: ModelProvider["type"]): AgentInstance {
  return type === "anthropic" ? "claudeAgent" : "codex";
}

export async function pickModel(
  page: Page,
  provider: ModelProvider,
  instance: AgentInstance = agentFor(provider.type),
) {
  const slug = provider.models[0]!;
  const slugLabel = new RegExp(slug.replace(/[.*+?^${}()|[\]\\]/g, "\\$&"), "i");
  const trigger = page.locator('[data-chat-provider-model-picker="true"]').first();
  const picker = page.locator('[data-model-picker-content="true"]');
  await expect(trigger).toBeVisible();
  const openOnInstance = async () => {
    await trigger.click();
    await expect(picker).toBeVisible();
    const entry = picker.locator(
      `[data-model-picker-sidebar="true"] [data-model-picker-provider="${instance}"] button`,
    );
    await expect(
      entry,
      `provider instance ${instance} must be offered by the picker`,
    ).toBeEnabled();
    await entry.click();
    await expect(entry).toHaveAttribute("aria-pressed", "true");
    const option = picker.getByRole("option").filter({ hasText: slugLabel }).first();
    await expect(option, `model ${slug} must be listed under ${instance}`).toBeVisible();
    return option;
  };
  const close = async () => {
    await picker.getByPlaceholder("Search models...").press("Escape");
    await expect(picker).toBeHidden();
  };
  let option = await openOnInstance();
  if ((await option.getAttribute("data-selected")) === null) {
    await option.click();
    if (await picker.isVisible()) await page.keyboard.press("Escape");
    await expect(picker).toBeHidden();
    option = await openOnInstance();
  }
  await expect(option, `model ${slug} must be selected under ${instance}`).toHaveAttribute(
    "data-selected",
  );
  await close();
  await expect(trigger).toContainText(slugLabel);
}

export async function send(page: Page, text: string) {
  await composer(page).fill(text);
  await composer(page).press("Enter");
}

export async function waitReply(page: Page, marker: string, timeout = 240_000) {
  await expect
    .poll(
      async () => ({
        replyObserved: (await page.locator("main").innerText()).includes(marker),
        turnFinished: !(await busy(page).isVisible()),
      }),
      { timeout, message: "The real model must finish and return the expected reply" },
    )
    .toEqual({ replyObserved: true, turnFinished: true });
}

export function replyPrompt(marker: string) {
  const half = Math.floor(marker.length / 2);
  return `Reply only with the concatenation of these two strings, with no spaces or punctuation: "${marker.slice(0, half)}" and "${marker.slice(half)}".`;
}

export const threadURL = /\/[0-9a-f-]{36}\/[0-9a-f-]{36}$/i;

export function marker(prefix: string) {
  return `${prefix}${randomUUID().replaceAll("-", "")}`;
}

export async function fullAccess(page: Page) {
  const chip = page.getByRole("button", { name: /^Permissions: / }).first();
  if (!(await chip.isVisible().catch(() => false))) return;
  if ((await chip.getAttribute("aria-label")) === "Permissions: Full access") return;
  await chip.click();
  await page.getByRole("menuitemradio", { name: "Full access" }).first().click();
}

export async function beginTurn(
  page: Page,
  provider: ModelProvider,
  command: string,
  marker: string,
) {
  await pickModel(page, provider);
  await fullAccess(page);
  await send(
    page,
    `Run exactly this shell command and wait for it to finish successfully: ${command}\nThen ${replyPrompt(marker)}`,
  );
  await expect(page).toHaveURL(threadURL, { timeout: 60_000 });
  await expect(busy(page)).toBeVisible({ timeout: 60_000 });
}
