import type { components } from "@opengent/sdk";

import { isApiError } from "~/api/errors";

type Check = components["schemas"]["K8sCredentialCheck"];

export const K8S_CREDENTIAL_KINDS = ["kubeconfig", "token"] as const;

export type K8sCredentialInputState = {
  kind: (typeof K8S_CREDENTIAL_KINDS)[number];
  kubeconfig: string;
  apiServer: string;
  ca: string;
  token: string;
};

export const emptyK8sCredential: K8sCredentialInputState = {
  kind: "token",
  kubeconfig: "",
  apiServer: "",
  ca: "",
  token: "",
};

export function isK8sCredentialDirty(v: K8sCredentialInputState): boolean {
  if (v === emptyK8sCredential) return false;
  return (
    v.kind !== emptyK8sCredential.kind ||
    v.kubeconfig !== emptyK8sCredential.kubeconfig ||
    v.apiServer !== emptyK8sCredential.apiServer ||
    v.ca !== emptyK8sCredential.ca ||
    v.token !== emptyK8sCredential.token
  );
}

export function k8sCredentialValid(v: K8sCredentialInputState): boolean {
  return v.kind === "kubeconfig"
    ? v.kubeconfig.trim() !== ""
    : /^https:\/\/\S+$/.test(v.apiServer) && v.ca.trim() !== "" && v.token.trim() !== "";
}

export function k8sCredentialBody(
  v: K8sCredentialInputState,
): components["schemas"]["K8sCredentialInput"] {
  return v.kind === "kubeconfig"
    ? { kind: v.kind, kubeconfig: v.kubeconfig, insecure_skip_tls_verify: false }
    : {
        kind: v.kind,
        api_server: v.apiServer,
        ca_pem: v.ca,
        token: v.token.trim(),
        insecure_skip_tls_verify: false,
      };
}

export function extractK8sCheckError(err: unknown): Check | null {
  if (!isApiError(err, "INVALID_ARGUMENT")) return null;
  const details = err.details as { field?: string; check?: Check } | undefined;
  if (!details?.check) return null;
  return details.field === "k8s_credential" || details.field === "credential"
    ? details.check
    : null;
}
