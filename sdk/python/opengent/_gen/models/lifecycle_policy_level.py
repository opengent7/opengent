from enum import Enum


class LifecyclePolicyLevel(str, Enum):
    INSTANCE = "instance"
    INSTANCE_CLASS = "instance_class"
    PROJECT = "project"
    TARGET = "target"
    TENANT = "tenant"

    def __str__(self) -> str:
        return str(self.value)
