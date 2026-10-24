from enum import Enum


class SandboxTargetSettingsResourceShape(str, Enum):
    REJECT = "reject"
    ROUND_UP = "round_up"

    def __str__(self) -> str:
        return str(self.value)
