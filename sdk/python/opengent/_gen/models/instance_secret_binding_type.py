from enum import Enum


class InstanceSecretBindingType(str, Enum):
    API_KEY = "api_key"
    ENV = "env"
    FILE = "file"

    def __str__(self) -> str:
        return str(self.value)
