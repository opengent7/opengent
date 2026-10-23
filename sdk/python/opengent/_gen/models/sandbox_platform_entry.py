from enum import Enum


class SandboxPlatformEntry(str, Enum):
    DIRECT = "direct"
    RELAY = "relay"

    def __str__(self) -> str:
        return str(self.value)
