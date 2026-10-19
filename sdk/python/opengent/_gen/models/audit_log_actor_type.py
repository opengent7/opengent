from enum import Enum


class AuditLogActorType(str, Enum):
    SERVICE_ACCOUNT = "service_account"
    SYSTEM = "system"
    USER = "user"

    def __str__(self) -> str:
        return str(self.value)
