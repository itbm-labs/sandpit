from enum import StrEnum


class SecretPlace(StrEnum):
    SECRET_PLACE_BODY = "body"
    SECRET_PLACE_HEADER = "header"
    SECRET_PLACE_QUERY = "query"

    def __str__(self) -> str:
        return str(self.value)
