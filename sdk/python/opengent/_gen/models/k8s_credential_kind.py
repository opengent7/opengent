from enum import Enum


class K8SCredentialKind(str, Enum):
    KUBECONFIG = "kubeconfig"
    TOKEN = "token"

    def __str__(self) -> str:
        return str(self.value)
