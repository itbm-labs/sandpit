from enum import StrEnum


class TLSClientBundleFormat(StrEnum):
    TLS_CLIENT_BUNDLE_FORMAT_V1 = "sandpit-tls-client/1"

    def __str__(self) -> str:
        return str(self.value)
