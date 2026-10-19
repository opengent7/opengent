from enum import Enum


class CreateTargetRequestType(str, Enum):
    DOCKER = "docker"
    KUBERNETES = "kubernetes"
    SANDBOX = "sandbox"
    SSH = "ssh"

    def __str__(self) -> str:
        return str(self.value)
