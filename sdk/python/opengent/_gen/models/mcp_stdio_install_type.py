from enum import Enum


class McpStdioInstallType(str, Enum):
    NPM = "npm"
    PYPI = "pypi"

    def __str__(self) -> str:
        return str(self.value)
