from enum import Enum


class InstanceEnvironmentIdStatus(str, Enum):
    APPLIED = "applied"
    CONFIRMING = "confirming"
    OUTDATED = "outdated"

    def __str__(self) -> str:
        return str(self.value)
