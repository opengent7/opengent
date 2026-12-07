from enum import Enum


class ModelGatewayPolicyMode(str, Enum):
    AUDIT_ONLY = "audit_only"
    ENFORCE = "enforce"

    def __str__(self) -> str:
        return str(self.value)
