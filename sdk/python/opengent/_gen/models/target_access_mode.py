from enum import Enum


class TargetAccessMode(str, Enum):
    AGENT = "agent"
    API = "api"

    def __str__(self) -> str:
        return str(self.value)
