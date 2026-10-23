from enum import Enum


class CustomImageBuildPlatform(str, Enum):
    LINUXAMD64 = "linux/amd64"
    LINUXARM64 = "linux/arm64"

    def __str__(self) -> str:
        return str(self.value)
