from enum import Enum


class CustomImageScope(str, Enum):
    PROJECT = "project"
    TENANT = "tenant"

    def __str__(self) -> str:
        return str(self.value)
