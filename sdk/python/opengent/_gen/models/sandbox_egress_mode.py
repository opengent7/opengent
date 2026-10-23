from enum import Enum


class SandboxEgressMode(str, Enum):
    PLATFORM = "platform"
    TUNNEL = "tunnel"

    def __str__(self) -> str:
        return str(self.value)
