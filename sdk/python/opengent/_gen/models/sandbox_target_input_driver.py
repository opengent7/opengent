from enum import Enum


class SandboxTargetInputDriver(str, Enum):
    E2B = "e2b"
    OPENSANDBOX = "opensandbox"

    def __str__(self) -> str:
        return str(self.value)
