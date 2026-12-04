from enum import Enum


class UpdateSandboxTargetRequestEgressPolicy(str, Enum):
    CLUSTER = "cluster"
    SANDBOX = "sandbox"

    def __str__(self) -> str:
        return str(self.value)
