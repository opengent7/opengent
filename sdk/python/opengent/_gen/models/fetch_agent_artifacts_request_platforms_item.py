from enum import Enum


class FetchAgentArtifactsRequestPlatformsItem(str, Enum):
    LINUX_ARM64 = "linux-arm64"
    LINUX_X64 = "linux-x64"

    def __str__(self) -> str:
        return str(self.value)
