"""Checks what the documentation says. The example runs as an author would run it."""

import re
import subprocess
import sys
from collections.abc import Callable
from pathlib import Path

import grpc
import pytest
from conftest import Hosted, initialize_request, run_blitz, tick
from opentelemetry.proto.logs.v1.logs_pb2 import ResourceLogs

import blitz_plugin as blitz
from blitz_plugin import plugin_pb2 as pb

EXAMPLE = Path(__file__).parents[1] / "examples" / "door_badges.py"
README = (Path(__file__).parents[1] / "README.md").read_text()
CONTRACT = (Path(__file__).parents[3] / "docs" / "plugin-interface.md").read_text()


def block(language: str) -> str:
    (found,) = re.findall(rf"```{language}\n(.*?)```", README, re.DOTALL)
    return str(found)


def test_example(host: Callable[..., Hosted]) -> None:
    assert block("python") == EXAMPLE.read_text()
    client = host(EXAMPLE).connect()
    description = client.Describe(pb.DescribeRequest())
    assert (description.name, list(description.producer.type_urls)) == ("door-badges", [blitz.LOGS])

    with pytest.raises(grpc.RpcError) as caught:
        client.Initialize(initialize_request(doors="lobby"))
    assert caught.value.code() == grpc.StatusCode.INVALID_ARGUMENT
    client.Initialize(initialize_request(doors=["pharmacy"]))
    (record,) = client.records(tick(1))
    logs = blitz.unpack(record, ResourceLogs)
    (log,) = logs.scope_logs[0].log_records
    want = re.escape(block("text").strip()).replace("mgarcia", "(jsmith|mgarcia|wchen)")
    assert re.fullmatch(want, log.body.string_value), log.body.string_value
    assert log.time_unix_nano == tick(1).tick.time.ToNanoseconds()
    assert client.records(tick(1)) == [record]


def test_install_and_run(build: Callable[[str], Path], tmp_path: Path) -> None:
    """Follows the guide with the real blitz command, except for installing the SDK."""
    (tmp_path / ".venv").symlink_to(sys.prefix)
    (tmp_path / "door_badges.py").write_text(block("python"))
    (tmp_path / "config.yaml").write_text(block("yaml"))
    (commands,) = re.findall(r"```sh\n(mkdir .*?)```", README, re.DOTALL)
    subprocess.run(["sh", "-ec", commands], cwd=tmp_path, check=True)
    done = run_blitz(build, tmp_path)
    assert done.returncode == 0, done.stdout + done.stderr
    lines = re.findall(r"^\S+Z badge accepted user=\S+ door=pharmacy$", done.stdout, re.MULTILINE)
    assert len(lines) == 2, done.stdout


def test_random_numbers_in_the_contract() -> None:
    rows = re.findall(r"^\| `(Random\S.*?)` \| `(.+?)` \|$", CONTRACT, re.MULTILINE)
    assert len(rows) == 6
    for expression, result in rows:
        assert repr(eval(expression, {"Random": blitz.Random})) == result, expression
