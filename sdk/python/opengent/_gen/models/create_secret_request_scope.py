from enum import Enum


class CreateSecretRequestScope(str, Enum):
    PROJECT = "project"
    TENANT = "tenant"
    USER = "user"

    def __str__(self) -> str:
        return str(self.value)
