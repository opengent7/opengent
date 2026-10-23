from enum import Enum


class SandboxCapabilitiesPersistence(str, Enum):
    DISK = "disk"
    PAUSE = "pause"
    SNAPSHOT = "snapshot"

    def __str__(self) -> str:
        return str(self.value)
