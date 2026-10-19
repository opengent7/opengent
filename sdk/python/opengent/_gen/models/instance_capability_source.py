from enum import Enum


class InstanceCapabilitySource(str, Enum):
    PROJECT = "project"
    TENANT = "tenant"

    def __str__(self) -> str:
        return str(self.value)
