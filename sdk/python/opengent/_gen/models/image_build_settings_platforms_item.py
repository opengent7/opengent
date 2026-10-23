from enum import Enum


class ImageBuildSettingsPlatformsItem(str, Enum):
    LINUXAMD64 = "linux/amd64"
    LINUXARM64 = "linux/arm64"

    def __str__(self) -> str:
        return str(self.value)
