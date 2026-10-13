import { describe, expect, it } from "vite-plus/test";

import { inviteLink } from "~/features/users/inviteLink";

describe("inviteLink", () => {
  it("matches the e-mail link format", () => {
    expect(inviteLink("ogi_abc+/", "https://opengent.example.com")).toBe(
      "https://opengent.example.com/invite#token=ogi_abc%2B%2F",
    );
  });
});
