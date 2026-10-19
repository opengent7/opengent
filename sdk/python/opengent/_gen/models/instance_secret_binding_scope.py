from enum import Enum


class InstanceSecretBindingScope(str, Enum):
    PROJECT = "project"
    TENANT = "tenant"
    USER = "user"

    def __str__(self) -> str:
        return str(self.value)
