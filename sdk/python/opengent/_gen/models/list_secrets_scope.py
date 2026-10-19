from enum import Enum


class ListSecretsScope(str, Enum):
    PROJECT = "project"
    TENANT = "tenant"
    USER = "user"

    def __str__(self) -> str:
        return str(self.value)
