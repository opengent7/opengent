from enum import Enum


class VerifySignupBodyRefreshTokenDelivery(str, Enum):
    BODY = "body"
    COOKIE = "cookie"

    def __str__(self) -> str:
        return str(self.value)
