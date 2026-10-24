from enum import Enum


class ModelGatewayReconciliationDifferenceKind(str, Enum):
    COST_MISMATCH = "cost_mismatch"
    MISSING_IN_OPENGENT = "missing_in_opengent"
    MISSING_ON_BACKEND = "missing_on_backend"
    TOKEN_MISMATCH = "token_mismatch"

    def __str__(self) -> str:
        return str(self.value)
