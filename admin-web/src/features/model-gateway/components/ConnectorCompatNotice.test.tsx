import { render, screen } from "@testing-library/react";
import { expect, it } from "vite-plus/test";

import { ConnectorCompatNotice } from "~/features/model-gateway/components/ConnectorCompatNotice";
import { CONNECTOR_COMPAT } from "~/features/model-gateway/connectorCompat";

it("shows the pinned version and the known log note for each released external connector", () => {
  for (const [key, compat] of Object.entries(CONNECTOR_COMPAT)) {
    const { unmount } = render(
      <ConnectorCompatNotice pluginKey={key as keyof typeof CONNECTOR_COMPAT} />,
    );
    const notice = screen.getByTestId("connector-compat");
    expect(notice).toHaveTextContent("兼容版本");
    expect(notice).toHaveTextContent(compat.version);
    expect(notice).toHaveTextContent("已知：");
    expect(notice).not.toHaveTextContent("BLOCKED");
    unmount();
  }
});

it("mentions the opt-in deployment for Sub2API", () => {
  render(<ConnectorCompatNotice pluginKey="sub2api" />);
  expect(screen.getByTestId("connector-compat")).toHaveTextContent("按需启用");
});

it("shows nothing for the built-in kernel", () => {
  render(<ConnectorCompatNotice pluginKey="opengent" />);
  expect(screen.queryByTestId("connector-compat")).toBeNull();
});
