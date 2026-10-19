from enum import Enum


class NativeAuthorizationRequestCodeChallengeMethod(str, Enum):
    S256 = "S256"

    def __str__(self) -> str:
        return str(self.value)
