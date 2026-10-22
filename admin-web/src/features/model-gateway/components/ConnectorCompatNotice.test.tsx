import { render, screen } from "@testing-library/react";
import { expect, it } from "vite-plus/test";

import { ConnectorCompatNotice } from "~/features/model-gateway/components/ConnectorCompatNotice";
import { CONNECTOR_COMPAT } from "~/features/model-gateway/connectorCompat";

it("shows the pinned version and the BLOCKED notice for each external connector", () => {
  for (const [key, compat] of Object.entries(CONNECTOR_COMPAT)) {
    const { unmount } = render(
      <ConnectorCompatNotice pluginKey={key as keyof typeof CONNECTOR_COMPAT} />,
    );
    const notice = screen.getByTestId("connector-compat");
    expect(notice).toHaveTextContent(compat.version);
    expect(notice).toHaveTextContent("未放行成员流量（BLOCKED）");
    expect(notice).toHaveTextContent("原因：");
    unmount();
  }
});

it("shows nothing for the built-in kernel", () => {
  render(<ConnectorCompatNotice pluginKey="opengent" />);
  expect(screen.queryByTestId("connector-compat")).toBeNull();
});
