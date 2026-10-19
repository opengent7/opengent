from enum import Enum


class TargetVisibility(str, Enum):
    PROJECTS = "projects"
    TENANT = "tenant"

    def __str__(self) -> str:
        return str(self.value)
