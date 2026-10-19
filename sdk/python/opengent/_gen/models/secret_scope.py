from enum import Enum


class SecretScope(str, Enum):
    PROJECT = "project"
    TENANT = "tenant"
    USER = "user"

    def __str__(self) -> str:
        return str(self.value)
