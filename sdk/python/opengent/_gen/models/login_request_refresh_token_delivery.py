from enum import Enum


class LoginRequestRefreshTokenDelivery(str, Enum):
    BODY = "body"
    COOKIE = "cookie"

    def __str__(self) -> str:
        return str(self.value)
