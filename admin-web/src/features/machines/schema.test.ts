import { describe, expect, it } from "vite-plus/test";

import { sshInstallSchema } from "~/features/machines/schema";

const VALID_PRIVATE_KEY = {
  host: "10.0.0.21",
  port: 22,
  username: "ubuntu",
  auth_method: "private_key" as const,
  private_key: "-----BEGIN OPENSSH PRIVATE KEY-----\ntest\n-----END OPENSSH PRIVATE KEY-----",
  password: "",
  host_key_fingerprint: "SHA256:abc123",
  keep_credential: false,
};

describe("sshInstallSchema", () => {
  it("accepts exactly the credential selected by the authentication method", () => {
    expect(sshInstallSchema.safeParse(VALID_PRIVATE_KEY).success).toBe(true);
    expect(
      sshInstallSchema.safeParse({
        ...VALID_PRIVATE_KEY,
        auth_method: "password",
        private_key: "",
        password: "correct horse battery staple",
      }).success,
    ).toBe(true);

    expect(
      sshInstallSchema.safeParse({ ...VALID_PRIVATE_KEY, private_key: "", password: "" }).success,
    ).toBe(false);
    expect(
      sshInstallSchema.safeParse({
        ...VALID_PRIVATE_KEY,
        password: "must-not-be-sent-with-a-key",
      }).success,
    ).toBe(false);
  });

  it("requires the host and username", () => {
    expect(sshInstallSchema.safeParse({ ...VALID_PRIVATE_KEY, host: "" }).success).toBe(false);
    expect(sshInstallSchema.safeParse({ ...VALID_PRIVATE_KEY, username: "" }).success).toBe(false);
  });

  it.each([
    { host: "root@10.0.0.21" },
    { host: "10.0.0.21/24" },
    { host: "my host" },
    { username: "ubuntu@host" },
    { username: "ubuntu:pw" },
    { username: "my user" },
  ])("rejects characters the server rejects: %j", (patch) => {
    expect(sshInstallSchema.safeParse({ ...VALID_PRIVATE_KEY, ...patch }).success).toBe(false);
  });

  it("accepts host names, IPv6 addresses and dotted user names", () => {
    for (const host of ["build-01.example.com", "2001:db8::1"]) {
      expect(sshInstallSchema.safeParse({ ...VALID_PRIVATE_KEY, host }).success).toBe(true);
    }
    expect(
      sshInstallSchema.safeParse({ ...VALID_PRIVATE_KEY, username: "first.last" }).success,
    ).toBe(true);
  });

  it("accepts an empty fingerprint or one beginning with SHA256", () => {
    expect(
      sshInstallSchema.safeParse({ ...VALID_PRIVATE_KEY, host_key_fingerprint: "" }).success,
    ).toBe(true);
    expect(sshInstallSchema.safeParse(VALID_PRIVATE_KEY).success).toBe(true);
    expect(
      sshInstallSchema.safeParse({
        ...VALID_PRIVATE_KEY,
        host_key_fingerprint: "MD5:aa:bb:cc",
      }).success,
    ).toBe(false);
  });
});
