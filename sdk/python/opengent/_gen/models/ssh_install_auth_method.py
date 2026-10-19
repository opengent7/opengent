from enum import Enum


class SSHInstallAuthMethod(str, Enum):
    PASSWORD = "password"
    PRIVATE_KEY = "private_key"

    def __str__(self) -> str:
        return str(self.value)
