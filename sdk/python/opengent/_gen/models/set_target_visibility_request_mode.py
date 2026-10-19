from enum import Enum


class SetTargetVisibilityRequestMode(str, Enum):
    PROJECTS = "projects"
    TENANT = "tenant"

    def __str__(self) -> str:
        return str(self.value)
