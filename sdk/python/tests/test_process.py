import json
import logging
from concurrent.futures import ThreadPoolExecutor

import grpc
import pytest

from blitz_plugin import _process


def test_log_format() -> None:
    formatter = _process._HclogFormatter()
    for level, name in (
        (50, "error"),
        (40, "error"),
        (30, "warn"),
        (20, "info"),
        (10, "debug"),
        (5, "debug"),
    ):
        record = logging.LogRecord("acme", level, "a.py", 1, "%s\nb", ("a",), None)
        record.created = 1_700_000_000.5
        assert json.loads(formatter.format(record)) == {
            "@level": name,
            "@message": "a\nb",
            "@timestamp": "2023-11-14T22:13:20.500000+00:00",
            "logger": "acme",
        }


def test_the_authors_logging_stays(monkeypatch: pytest.MonkeyPatch) -> None:
    handler = logging.NullHandler()
    monkeypatch.setattr(logging.getLogger(), "handlers", [handler])
    _process._configure_logging()
    assert logging.getLogger().handlers == [handler]


def test_loopback_port_where_there_are_no_unix_sockets() -> None:
    with ThreadPoolExecutor(1) as executor:
        first, second, third = (grpc.server(executor, options=_process._SERVER_OPTIONS) for _ in range(3))
        with _process._listen(first, {}, windows=True) as address:
            network, _, port = address.partition("|127.0.0.1:")
            assert network == "tcp"
            first.start()
            only = {"PLUGIN_MIN_PORT": port, "PLUGIN_MAX_PORT": port}
            with pytest.raises(RuntimeError, match=f"no free port from {port} to {port}"):
                with _process._listen(second, only, windows=True):
                    pass
            more = {"PLUGIN_MIN_PORT": port, "PLUGIN_MAX_PORT": str(int(port) + 50)}
            with _process._listen(third, more, windows=True) as other:
                assert int(port) < int(other.rpartition(":")[2]) <= int(port) + 50
        for server in (first, second, third):
            server.stop(None).wait()


def test_automatic_mtls_is_refused(monkeypatch: pytest.MonkeyPatch) -> None:
    monkeypatch.setenv("PLUGIN_PROTOCOL_VERSIONS", "1")
    monkeypatch.setenv("PLUGIN_CLIENT_CERT", "-----BEGIN CERTIFICATE-----")
    with pytest.raises(SystemExit, match="AutoMTLS"):
        _process.serve(None)  # type: ignore[arg-type]


def test_started_by_hand(monkeypatch: pytest.MonkeyPatch) -> None:
    monkeypatch.delenv("PLUGIN_PROTOCOL_VERSIONS", raising=False)
    with pytest.raises(SystemExit, match="Blitz starts it"):
        _process.serve(None)  # type: ignore[arg-type]
