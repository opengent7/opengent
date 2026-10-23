from enum import Enum


class SandboxCapabilitiesEgress(str, Enum):
    NONE = "none"
    PLATFORM = "platform"
    PROXY = "proxy"
    TUNNEL = "tunnel"

    def __str__(self) -> str:
        return str(self.value)
