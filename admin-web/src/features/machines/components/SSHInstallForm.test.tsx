import { OpenGentApiError, type components } from "@opengent/sdk";
import { screen, waitFor } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { afterEach, describe, expect, it, vi } from "vite-plus/test";

import { api } from "~/api/client";
import { Toaster } from "~/components/ui/toast";
import { machineKeys } from "~/features/machines/api";
import { SSHInstallForm } from "~/features/machines/components/SSHInstallForm";
import { i18n } from "~/i18n";
import { createTestQueryClient, fillInput, renderWithQueryClient } from "~/test/render";

type SSHInstall = components["schemas"]["SSHInstall"];

const PENDING_INSTALL: SSHInstall = {
  id: "shi_01",
  target_id: "tgt_ssh",
  host: "10.0.0.21",
  port: 22,
  username: "ubuntu",
  auth_method: "password",
  status: "pending",
  host_key_fingerprint: "",
  keep_credential: true,
  error: "",
  output: "",
  created_at: "2026-10-19T08:00:00Z",
};

const RUNNING_INSTALL: SSHInstall = {
  ...PENDING_INSTALL,
  status: "running",
  host_key_fingerprint: "SHA256:recorded-host-key",
  output: "checking sudo access",
};

const SUCCEEDED_INSTALL: SSHInstall = {
  ...RUNNING_INSTALL,
  status: "succeeded",
  output: "checking sudo access\nnode agent installed",
  finished_at: "2026-10-19T08:00:04Z",
};

const FAILED_INSTALL: SSHInstall = {
  ...RUNNING_INSTALL,
  status: "failed",
  error: "sudo access is unavailable",
  output: "checking sudo access\npreflight failed",
  finished_at: "2026-10-19T08:00:02Z",
};

function setup() {
  const client = createTestQueryClient();
  const invalidateQueries = vi.spyOn(client, "invalidateQueries");
  renderWithQueryClient(
    <Toaster>
      <SSHInstallForm tenant="acme" targetId="tgt_ssh" />
    </Toaster>,
    { client },
  );
  return { client, invalidateQueries };
}

async function fillRequiredFields(user: ReturnType<typeof userEvent.setup>) {
  await fillInput(user, screen.getByLabelText(i18n.t("machines:sshInstall.host")), "10.0.0.21");
  await fillInput(user, screen.getByLabelText(i18n.t("machines:sshInstall.username")), "ubuntu");
}

afterEach(() => {
  vi.useRealTimers();
  vi.restoreAllMocks();
});

describe("SSHInstallForm", () => {
  it("defaults to port 22 and requires the credential selected by the authentication method", async () => {
    const create = vi.spyOn(api.targets, "createSSHInstall");
    const user = userEvent.setup();
    setup();

    expect(screen.getByLabelText(i18n.t("machines:sshInstall.port"))).toHaveValue(22);
    expect(screen.getByLabelText(i18n.t("machines:sshInstall.privateKey"))).toBeVisible();
    expect(screen.queryByLabelText(i18n.t("machines:sshInstall.password"))).toBeNull();

    await fillRequiredFields(user);
    await user.click(screen.getByRole("button", { name: i18n.t("machines:sshInstall.submit") }));
    expect(create).not.toHaveBeenCalled();
    expect(screen.getByText(i18n.t("machines:sshInstall.validation.credential"))).toBeVisible();

    await fillInput(
      user,
      screen.getByLabelText(i18n.t("machines:sshInstall.privateKey")),
      "private-key",
    );

    await user.click(screen.getByRole("button", { name: i18n.t("machines:sshInstall.password") }));
    expect(screen.queryByLabelText(i18n.t("machines:sshInstall.privateKey"))).toBeNull();
    expect(screen.getByLabelText(i18n.t("machines:sshInstall.password"))).toBeVisible();

    await fillInput(
      user,
      screen.getByLabelText(i18n.t("machines:sshInstall.password")),
      "temporary-password",
    );
    await user.click(
      screen.getByRole("button", { name: i18n.t("machines:sshInstall.privateKey") }),
    );
    expect(screen.getByLabelText(i18n.t("machines:sshInstall.privateKey"))).toHaveValue("");
    await user.click(screen.getByRole("button", { name: i18n.t("machines:sshInstall.password") }));
    expect(screen.getByLabelText(i18n.t("machines:sshInstall.password"))).toHaveValue("");
    await fillInput(
      user,
      screen.getByLabelText(i18n.t("machines:sshInstall.password")),
      "temporary-password",
    );
    await fillInput(
      user,
      screen.getByLabelText(i18n.t("machines:sshInstall.fingerprint")),
      "MD5:aa:bb:cc",
    );
    await user.click(screen.getByRole("button", { name: i18n.t("machines:sshInstall.submit") }));
    expect(create).not.toHaveBeenCalled();
    expect(screen.getByText(i18n.t("machines:sshInstall.validation.fingerprint"))).toBeVisible();
  });

  it("submits a private key with a pinned fingerprint and does not keep it by default", async () => {
    const succeededWithKey: SSHInstall = {
      ...SUCCEEDED_INSTALL,
      auth_method: "private_key",
      keep_credential: false,
    };
    const create = vi.spyOn(api.targets, "createSSHInstall").mockResolvedValue(succeededWithKey);
    vi.spyOn(api.targets, "getSSHInstall").mockResolvedValue(succeededWithKey);
    const user = userEvent.setup();
    setup();

    await fillRequiredFields(user);
    const privateKey = screen.getByLabelText(i18n.t("machines:sshInstall.privateKey"));
    await fillInput(user, privateKey, "private-key");
    await fillInput(
      user,
      screen.getByLabelText(i18n.t("machines:sshInstall.fingerprint")),
      "SHA256:recorded-host-key",
    );
    await user.click(screen.getByRole("button", { name: i18n.t("machines:sshInstall.submit") }));

    await waitFor(() =>
      expect(create).toHaveBeenCalledWith({
        path: { target: "tgt_ssh" },
        headers: { "X-OpenGent-Tenant": "acme" },
        body: {
          host: "10.0.0.21",
          port: 22,
          username: "ubuntu",
          private_key: "private-key",
          host_key_fingerprint: "SHA256:recorded-host-key",
          keep_credential: false,
        },
      }),
    );
    expect(privateKey).toHaveValue("");
  });

  it("submits only the password credential, clears it, and shows the polled result", async () => {
    vi.useFakeTimers({ shouldAdvanceTime: true });
    const create = vi.spyOn(api.targets, "createSSHInstall").mockResolvedValue(PENDING_INSTALL);
    const get = vi
      .spyOn(api.targets, "getSSHInstall")
      .mockResolvedValueOnce(RUNNING_INSTALL)
      .mockResolvedValue(SUCCEEDED_INSTALL);
    const user = userEvent.setup({ advanceTimers: vi.advanceTimersByTime });
    const { invalidateQueries } = setup();

    await fillRequiredFields(user);
    await user.click(screen.getByRole("button", { name: i18n.t("machines:sshInstall.password") }));
    const password = screen.getByLabelText(i18n.t("machines:sshInstall.password"));
    await fillInput(user, password, "temporary-password");
    await user.click(screen.getByRole("button", { name: i18n.t("machines:sshInstall.submit") }));

    await waitFor(() =>
      expect(create).toHaveBeenCalledWith({
        path: { target: "tgt_ssh" },
        headers: { "X-OpenGent-Tenant": "acme" },
        body: {
          host: "10.0.0.21",
          port: 22,
          username: "ubuntu",
          password: "temporary-password",
          keep_credential: false,
        },
      }),
    );
    expect(password).toHaveValue("");
    expect(await screen.findByText(i18n.t("status:operation.running"))).toBeVisible();
    expect(get).toHaveBeenCalledWith(
      expect.objectContaining({
        path: { target: "tgt_ssh", install: "shi_01" },
        headers: { "X-OpenGent-Tenant": "acme" },
      }),
    );

    await vi.advanceTimersByTimeAsync(2_100);
    expect(await screen.findByText(i18n.t("status:operation.succeeded"))).toBeVisible();
    expect(screen.getByText("SHA256:recorded-host-key")).toBeVisible();
    expect(screen.getByText(/node agent installed/)).toBeVisible();
    expect(get).toHaveBeenCalledTimes(2);
    await vi.advanceTimersByTimeAsync(2_100);
    expect(get).toHaveBeenCalledTimes(2);
    expect(invalidateQueries).toHaveBeenCalledWith({
      queryKey: machineKeys.target("acme", "tgt_ssh"),
      exact: true,
    });
    expect(invalidateQueries).toHaveBeenCalledWith({
      queryKey: machineKeys.nodes("acme", "tgt_ssh"),
      exact: true,
    });
  });

  it("shows a failed install error and output without invalidating target data", async () => {
    vi.spyOn(api.targets, "createSSHInstall").mockResolvedValue(PENDING_INSTALL);
    const get = vi.spyOn(api.targets, "getSSHInstall").mockResolvedValue(FAILED_INSTALL);
    const user = userEvent.setup();
    const { invalidateQueries } = setup();

    await fillRequiredFields(user);
    await user.click(screen.getByRole("button", { name: i18n.t("machines:sshInstall.password") }));
    await fillInput(
      user,
      screen.getByLabelText(i18n.t("machines:sshInstall.password")),
      "temporary-password",
    );
    await user.click(screen.getByRole("button", { name: i18n.t("machines:sshInstall.submit") }));

    expect(await screen.findByText(i18n.t("status:operation.failed"))).toBeVisible();
    expect(screen.getByText("sudo access is unavailable")).toBeVisible();
    expect(screen.getByText(/preflight failed/)).toBeVisible();
    expect(get).toHaveBeenCalledOnce();
    expect(invalidateQueries).not.toHaveBeenCalled();
  });

  it.each(["CONFLICT", "INVALID_STATE", "UNAVAILABLE"] as const)(
    "maps a %s response through the shared API error messages",
    async (code) => {
      vi.spyOn(api.targets, "createSSHInstall").mockRejectedValue(
        new OpenGentApiError(409, code, "server message must not be shown"),
      );
      const user = userEvent.setup();
      setup();

      await fillRequiredFields(user);
      await fillInput(
        user,
        screen.getByLabelText(i18n.t("machines:sshInstall.privateKey")),
        "private-key",
      );
      const privateKey = screen.getByLabelText(i18n.t("machines:sshInstall.privateKey"));
      await user.click(screen.getByRole("button", { name: i18n.t("machines:sshInstall.submit") }));

      expect(await screen.findByText(i18n.t(`machines:sshInstall.errors.${code}`))).toBeVisible();
      expect(privateKey).toHaveValue("");
      await user.click(
        screen.getByRole("button", { name: i18n.t("machines:sshInstall.password") }),
      );
      expect(screen.getByLabelText(i18n.t("machines:sshInstall.password"))).toHaveValue("");
      expect(screen.queryByText("server message must not be shown")).toBeNull();
    },
  );

  it("maps INVALID_ARGUMENT on host_key_fingerprint to the fingerprint field error", async () => {
    vi.spyOn(api.targets, "createSSHInstall").mockRejectedValue(
      new OpenGentApiError(400, "INVALID_ARGUMENT", "host_key_fingerprint is required", {
        field: "host_key_fingerprint",
      }),
    );
    const user = userEvent.setup();
    setup();

    await fillRequiredFields(user);
    await fillInput(
      user,
      screen.getByLabelText(i18n.t("machines:sshInstall.privateKey")),
      "private-key",
    );
    await user.click(screen.getByRole("button", { name: i18n.t("machines:sshInstall.submit") }));

    expect(
      await screen.findByText(i18n.t("machines:sshInstall.validation.fingerprintRequired")),
    ).toBeVisible();
  });
});
