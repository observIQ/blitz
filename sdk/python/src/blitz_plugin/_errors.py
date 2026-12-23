"""The errors a plugin raises to tell Blitz what went wrong."""

import grpc


class PluginError(Exception):
    """A failure with a message for the user. Do not put secrets in it.

    Any other exception fails the call too, with its type and text as the message
    and a traceback in the log.
    """

    code = grpc.StatusCode.INTERNAL

    def __init__(self, message: str, code: grpc.StatusCode | None = None) -> None:
        """Set the message, and a gRPC status code if none of the subclasses fits."""
        super().__init__(message)
        if code is not None:
            self.code = code


class ConfigError(PluginError):
    """The plugin's configuration is wrong. Say what the user has to change."""

    code = grpc.StatusCode.INVALID_ARGUMENT


class RetryableError(PluginError):
    """It did not work this time. Only after this one may Blitz send a batch again."""

    code = grpc.StatusCode.UNAVAILABLE
