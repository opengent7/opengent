from enum import Enum


class TargetRole(str, Enum):
    BUILDER = "builder"
    INSTANCES = "instances"

    def __str__(self) -> str:
        return str(self.value)
