import type { components } from "@opengent/sdk";
import { z } from "zod";

const validationKey = {
  host: "machines:sshInstall.validation.host",
  port: "machines:sshInstall.validation.port",
  username: "machines:sshInstall.validation.username",
  credential: "machines:sshInstall.validation.credential",
  fingerprint: "machines:sshInstall.validation.fingerprint",
} as const;

/** 经 SSH 安装表单；凭据字段只校验是否存在，不修改其原始内容。 */
export const sshInstallSchema = z
  .object({
    // 与后端 SSHInstallInput.validate 一致：主机不含空白、/ 与 @，用户名不含空白、@ 与 :。
    host: z
      .string()
      .trim()
      .min(1, validationKey.host)
      .max(253, validationKey.host)
      .regex(/^[^\s/@]+$/, validationKey.host),
    port: z
      .number({ error: validationKey.port })
      .int(validationKey.port)
      .min(1, validationKey.port)
      .max(65_535, validationKey.port),
    username: z
      .string()
      .trim()
      .min(1, validationKey.username)
      .max(64, validationKey.username)
      .regex(/^[^\s@:]+$/, validationKey.username),
    auth_method: z.enum(["private_key", "password"]),
    private_key: z.string().max(16_384, validationKey.credential),
    password: z.string().max(1_024, validationKey.credential),
    host_key_fingerprint: z
      .string()
      .trim()
      .max(128, validationKey.fingerprint)
      .refine((value) => value === "" || value.startsWith("SHA256:"), validationKey.fingerprint),
    keep_credential: z.boolean(),
  })
  .superRefine((value, context) => {
    const hasPrivateKey = value.private_key.trim().length > 0;
    const hasPassword = value.password.trim().length > 0;
    const validCredential =
      value.auth_method === "private_key"
        ? hasPrivateKey && !hasPassword
        : hasPassword && !hasPrivateKey;

    if (!validCredential) {
      context.addIssue({
        code: "custom",
        message: validationKey.credential,
        path: [value.auth_method === "private_key" ? "private_key" : "password"],
      });
    }
  });

export type SSHInstallFormValues = z.infer<typeof sshInstallSchema>;
export type SSHInstallRequest = components["schemas"]["SSHInstallRequest"];

/** 把已校验的表单值转换为 SDK 请求，并排除未选择的凭据字段。 */
export function sshInstallBody(value: SSHInstallFormValues): SSHInstallRequest {
  const fingerprint = value.host_key_fingerprint.trim();
  const body: SSHInstallRequest = {
    host: value.host.trim(),
    port: value.port,
    username: value.username.trim(),
    keep_credential: value.keep_credential,
    ...(fingerprint ? { host_key_fingerprint: fingerprint } : {}),
  };

  if (value.auth_method === "private_key") body.private_key = value.private_key;
  else body.password = value.password;

  return body;
}
