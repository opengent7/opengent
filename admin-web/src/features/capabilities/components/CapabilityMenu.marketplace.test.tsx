import { screen, waitFor } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { expect, it, vi } from "vite-plus/test";
import { api } from "~/api/client";
import { renderWithQueryClient } from "~/test/render";
import { marketplaceQuery } from "../api";
import { CapabilityMenu } from "./CapabilityMenu";

it("refreshes installed marketplace flags in the current tenant after deleting a skill", async () => {
  const remove = vi.spyOn(api.skills, "delete").mockResolvedValue(undefined as never);
  try {
    const user = userEvent.setup();
    const { queryClient } = renderWithQueryClient(
      <CapabilityMenu
        tenant="acme"
        kind="skill"
        item={{ id: "skl_a", name: "alpha", status: "active" }}
        actions={[]}
        canBlock={false}
      />,
    );
    const keys = ["acme", "other"].map(
      (tenant) => marketplaceQuery(tenant, { kind: "skill", q: "alpha" }).queryKey,
    );
    for (const key of keys) queryClient.setQueryData(key, {} as never);
    await user.click(screen.getByRole("button"));
    await user.click(await screen.findByRole("menuitem", { name: /删除|Delete/ }));
    await user.click(await screen.findByRole("button", { name: /^删除$|^Delete$/ }));
    await waitFor(() => expect(remove).toHaveBeenCalledOnce());
    expect(keys.map((key) => queryClient.getQueryState(key)?.isInvalidated)).toEqual([true, false]);
  } finally {
    remove.mockRestore();
  }
});
