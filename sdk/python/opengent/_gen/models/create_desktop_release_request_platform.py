from enum import Enum


class CreateDesktopReleaseRequestPlatform(str, Enum):
    LINUX = "linux"
    MAC = "mac"
    WIN = "win"

    def __str__(self) -> str:
        return str(self.value)
