from enum import StrEnum


class SecretVerificationResult(StrEnum):
    SECRET_VERIFICATION_ACCEPTED = "accepted"
    SECRET_VERIFICATION_REFUSED = "refused"
    SECRET_VERIFICATION_UNKNOWN = "unknown"

    def __str__(self) -> str:
        return str(self.value)
