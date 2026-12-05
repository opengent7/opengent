from enum import Enum


class CreateGatewayMcpServerRequestScope(str, Enum):
    PROJECT = "project"
    TENANT = "tenant"

    def __str__(self) -> str:
        return str(self.value)
