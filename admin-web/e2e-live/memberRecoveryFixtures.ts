import { expect, test as base, type BrowserContext, type Page } from "@playwright/test";

import {
  RecoveryAPI,
  closeClientPage,
  enter,
  newWorkspace,
  readPrivateJSON,
  readProviders,
  signIn,
  type ModelProvider,
  type RecoveryState,
} from "./memberRecoverySupport";
import { armTerminal } from "./memberRecoveryStreams";

export type Platform = {
  api: RecoveryAPI;
  state: RecoveryState;
};

export type Recovery = Platform & {
  context: BrowserContext;
  instanceID: string;
  providers: ModelProvider[];
  browserSessionID: string;
};

export type Client = {
  page: Page;
  reopen: (options?: { navigate?: boolean }) => Promise<Page>;
};

export const recoveryStatePath = process.env.E2E_STATE_FILE ?? process.env.OPENGENT_E2E_STATE;

export const test = base.extend<{ client: Client }, { platform: Platform; recovery: Recovery }>({
  platform: [
    // eslint-disable-next-line no-empty-pattern -- Playwright fixture callbacks require object destructuring.
    async ({}, use, workerInfo) => {
      const baseURL = workerInfo.project.use.baseURL!;
      const state = readPrivateJSON(recoveryStatePath!) as RecoveryState;
      const api = new RecoveryAPI(new URL(baseURL).origin, state);
      await use({ api, state });
    },
    { scope: "worker" },
  ],
  recovery: [
    async ({ browser, platform }, use, workerInfo) => {
      const baseURL = workerInfo.project.use.baseURL!;
      const { api, state } = platform;
      const providers = readProviders();
      let instanceID: string | undefined;
      let context: BrowserContext | undefined;
      try {
        await api.configureProviders(providers);
        await api.makeRoom();
        const created = await api.call<{ instance: { id: string } }>("/instances", "POST", {
          name: `e2e-m3-recovery-${Date.now()}`,
          project_id: state.project,
        });
        instanceID = created.instance.id;
        api.registerInstance(instanceID);
        await api.waitState(instanceID, "running");
        // Avoid idle hibernation during the opt-in access-token lifetime check.
        await api.call(`/instances/${instanceID}:keep-awake`, "POST", { hours: 1 });
        context = await browser.newContext({
          baseURL,
          locale: "zh-CN",
          viewport: { width: 1400, height: 900 },
        });
        context.setDefaultTimeout(30_000);
        context.setDefaultNavigationTimeout(60_000);
        const existingSessions = new Set((await api.sessions()).map((session) => session.id));
        const loginPage = await signIn(context, state);
        const browserSessions = (await api.sessions()).filter(
          (session) => !existingSessions.has(session.id),
        );
        expect(browserSessions).toHaveLength(1);
        await loginPage.close();
        await use({
          api,
          context,
          instanceID,
          state,
          providers,
          browserSessionID: browserSessions[0]!.id,
        });
      } finally {
        try {
          await context?.close();
        } finally {
          if (instanceID) await api.purge(instanceID);
        }
      }
    },
    { scope: "worker", timeout: 600_000 },
  ],
  client: async ({ recovery }, use) => {
    // Each test has a fresh workspace/page but reuses one authenticated context.
    // No serial dependency on a preceding model turn, and no login per API poll.
    let page = await recovery.context.newPage();
    armTerminal(page);
    await page.goto("/");
    await enter(page, recovery.instanceID);
    await newWorkspace(page);
    const client: Client = {
      page,
      reopen: async (options) => {
        await closeClientPage(page);
        page = await recovery.context.newPage();
        armTerminal(page);
        client.page = page;
        if (options?.navigate !== false) await page.goto("/");
        return page;
      },
    };
    try {
      await use(client);
    } finally {
      await page.close();
    }
  },
});
