from enum import Enum


class UserPreferencesColorTheme(str, Enum):
    BLUE = "blue"
    GREEN = "green"
    ORANGE = "orange"
    SLATE = "slate"
    VIOLET = "violet"
    ZINC = "zinc"

    def __str__(self) -> str:
        return str(self.value)
