from enum import Enum


class EgressTranslationError(str, Enum):
    EGRESS_POLICY_TOO_LARGE = "egress_policy_too_large"
    EGRESS_RED_LINE_UNENFORCEABLE = "egress_red_line_unenforceable"

    def __str__(self) -> str:
        return str(self.value)
