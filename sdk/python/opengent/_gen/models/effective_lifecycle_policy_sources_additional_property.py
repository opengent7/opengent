from enum import Enum


class EffectiveLifecyclePolicySourcesAdditionalProperty(str, Enum):
    INSTANCE = "instance"
    INSTANCE_CLASS = "instance_class"
    PLATFORM = "platform"
    PROJECT = "project"
    TARGET = "target"
    TENANT = "tenant"

    def __str__(self) -> str:
        return str(self.value)
