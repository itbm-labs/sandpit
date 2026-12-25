from enum import StrEnum


class SecretStatusState(StrEnum):
    SECRET_STATE_HELPER_FAILED = "helper_failed"
    SECRET_STATE_OK = "ok"
    SECRET_STATE_REJECTED = "rejected"

    def __str__(self) -> str:
        return str(self.value)
