from enum import Enum


class SandboxTargetConfigEgressPolicy(str, Enum):
    CLUSTER = "cluster"
    SANDBOX = "sandbox"

    def __str__(self) -> str:
        return str(self.value)
