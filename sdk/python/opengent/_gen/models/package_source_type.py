from enum import Enum


class PackageSourceType(str, Enum):
    GIT = "git"
    UPLOAD = "upload"

    def __str__(self) -> str:
        return str(self.value)
