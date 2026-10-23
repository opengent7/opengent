from enum import Enum


class UpdateTargetRequestRole(str, Enum):
    BUILDER = "builder"
    INSTANCES = "instances"

    def __str__(self) -> str:
        return str(self.value)
