from enum import Enum


class SandboxCapabilitiesHibernate(str, Enum):
    PAUSE = "pause"
    STOP = "stop"

    def __str__(self) -> str:
        return str(self.value)
