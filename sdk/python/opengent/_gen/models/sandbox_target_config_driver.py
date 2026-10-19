from enum import Enum


class SandboxTargetConfigDriver(str, Enum):
    E2B = "e2b"
    OPENSANDBOX = "opensandbox"

    def __str__(self) -> str:
        return str(self.value)
