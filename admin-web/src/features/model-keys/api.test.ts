import { QueryClient } from "@tanstack/react-query";
import { afterEach, describe, expect, it, vi } from "vite-plus/test";

const listInstancesMock = vi.hoisted(() => vi.fn());

vi.mock("~/api/client", () => ({
  api: {
    instances: {
      list: listInstancesMock,
    },
  },
}));

import {
  BINDABLE_INSTANCE_STATES,
  type InstanceState,
  myProjectInstancesQuery,
} from "~/features/model-keys/api";
import { filterBindableInstances } from "~/features/model-keys/components/modelKeyForm";

afterEach(() => {
  listInstancesMock.mockReset();
});

const ALL_INSTANCE_STATES_MAP: Record<InstanceState, true> = {
  pending: true,
  provisioning: true,
  starting: true,
  running: true,
  hibernating: true,
  hibernated: true,
  waking: true,
  restarting: true,
  stopping: true,
  stopped: true,
  reclaiming: true,
  archived: true,
  purged: true,
  failed: true,
  unavailable: true,
  snapshotting: true,
  rebuilding: true,
  delete_pending: true,
  deleting: true,
};

describe("model-keys api", () => {
  it("keeps BINDABLE_INSTANCE_STATES in exact parity with filterBindableInstances", () => {
    const allStates = Object.keys(ALL_INSTANCE_STATES_MAP) as InstanceState[];
    const filtered = filterBindableInstances(
      allStates.map((state) => ({ id: `inst_${state}`, name: state, state })),
    ).map((inst) => inst.state);

    expect(new Set(BINDABLE_INSTANCE_STATES).size).toBe(BINDABLE_INSTANCE_STATES.length);
    expect([...BINDABLE_INSTANCE_STATES].sort()).toEqual([...filtered].sort());
    for (const inactive of ["archived", "purged", "delete_pending", "deleting"]) {
      expect(BINDABLE_INSTANCE_STATES).not.toContain(inactive);
    }
  });

  it("passes active BINDABLE_INSTANCE_STATES to api.instances.list in myProjectInstancesQuery", async () => {
    listInstancesMock.mockResolvedValue({
      items: [{ id: "inst_1", name: "Active Dev", state: "running" }],
    });
    const qc = new QueryClient({
      defaultOptions: { queries: { retry: false } },
    });

    const result = await qc.fetchQuery(myProjectInstancesQuery("acme", "prj_1", "usr_1"));

    expect(result.items).toHaveLength(1);
    expect(listInstancesMock).toHaveBeenCalledTimes(1);
    expect(listInstancesMock).toHaveBeenCalledWith(
      expect.objectContaining({
        query: {
          scope: "mine",
          project_id: "prj_1",
          state: [...BINDABLE_INSTANCE_STATES],
          page_size: 200,
          page_token: undefined,
        },
        headers: { "X-OpenGent-Tenant": "acme" },
      }),
    );
  });
});
