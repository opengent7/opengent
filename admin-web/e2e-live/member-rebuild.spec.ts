import { expect } from "@playwright/test";

import { recoveryStatePath, test } from "./memberRecoveryFixtures";
import {
  closeClientPage,
  composer,
  enter,
  marker,
  pickModel,
  replyPrompt,
  send,
  threadURL,
  waitReply,
} from "./memberRecoverySupport";
import { runTerminalCommand } from "./memberRecoveryStreams";

// M2 E2 uses a real Runtime and model, selected only by the manual E2E_M3 entry point.
test.skip(!recoveryStatePath, "E2E_STATE_FILE is not set");
test.skip(
  process.env.GITHUB_ACTIONS === "true",
  "M2 rebuild checks run only on development or test hosts",
);
test.setTimeout(900_000);

test("rebuild keeps the conversation and workspace (M2 E2)", async ({ client, recovery }) => {
  test.skip(
    !recovery.providers.length,
    "Set E2E_MODEL_PROVIDERS to a private JSON file with a real model provider; prepare only supplies a fake provider",
  );
  // The client fixture enters a new workspace; recovery registers and purges its instance.
  const page = client.page;
  const reply = marker("REBUILDREPLY");
  await pickModel(page, recovery.providers[0]!);
  await send(page, replyPrompt(reply));
  await expect(page).toHaveURL(threadURL, { timeout: 60_000 });
  await waitReply(page, reply);
  const url = page.url();

  // Keep the file marker distinct so terminal output cannot satisfy the reply assertion.
  const content = marker("REBUILDWORKSPACE");
  const file = `rebuild-${content}.txt`;
  await runTerminalCommand(page, `printf '%s' '${content}' > '${file}'`, marker("FILECREATED"));
  // The drawer state is remembered per thread; close it so the reopened page starts closed and the
  // terminal helper's toggle opens it rather than closing it.
  await page.getByRole("button", { name: "Toggle terminal drawer" }).click();
  // Reopening a fresh page after rebuilding must load the persisted conversation.
  await closeClientPage(page);

  const rebuilt = await recovery.api
    .call<{ instance: { id: string }; operation: { id: string; status: string } }>(
      `/instances/${recovery.instanceID}:rebuild`,
      "POST",
      {},
      "member",
    )
    .catch((error: unknown) => {
      // The API helper exposes only the HTTP status, keeping response bodies private.
      if (error instanceof Error && "status" in error && error.status === 503) {
        test.skip(
          true,
          "Rebuild returned HTTP 503 UNAVAILABLE; configure platform object storage for the pre-rebuild snapshot and restore",
        );
      }
      throw error;
    });
  expect(rebuilt.instance.id).toBe(recovery.instanceID);
  await recovery.api.waitOperation(rebuilt.operation);
  await recovery.api.waitState(recovery.instanceID, "running");

  const reopened = await client.reopen();
  await enter(reopened, recovery.instanceID);
  await reopened.goto(url);
  await expect(composer(reopened)).toBeVisible({ timeout: 60_000 });
  await waitReply(reopened, reply);
  await expect(reopened).toHaveURL(url);
  await runTerminalCommand(
    reopened,
    `test "$(cat '${file}')" = '${content}'`,
    marker("FILERESTORED"),
  );
});
