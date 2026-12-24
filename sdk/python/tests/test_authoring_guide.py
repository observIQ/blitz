"""Follows the part of docs/PLUGIN_AUTHORING.md about a plugin without an SDK."""

import re
import subprocess
import sys
from collections.abc import Callable
from pathlib import Path

import pytest
from conftest import run_blitz

REPOSITORY = Path(__file__).parents[3]
GUIDE = (REPOSITORY / "docs" / "PLUGIN_AUTHORING.md").read_text()


@pytest.mark.skipif(sys.platform == "win32", reason="the commands and the example are for Unix")
def test_without_sdk(build: Callable[[str], Path], tmp_path: Path) -> None:
    (commands,) = re.findall(r"```sh\n(python3 -m venv .*?)```", GUIDE, re.DOTALL)
    make, install, rest = commands.split("\n", 2)
    # The tests run in a virtual environment that has these already.
    assert (make, install) == (
        "python3 -m venv .venv",
        ".venv/bin/pip install grpcio-tools grpcio-health-checking opentelemetry-proto",
    )
    (tmp_path / ".venv").symlink_to(sys.prefix)
    for name in ("proto", "sdk"):
        (tmp_path / name).symlink_to(REPOSITORY / name)
    (tmp_path / "plugins").mkdir()
    subprocess.run(["sh", "-ec", rest], cwd=tmp_path, check=True)

    (tmp_path / "config.yaml").write_text("plugins: [{name: hello}]\noutput: {type: stdout}\n")
    done = run_blitz(build, tmp_path)
    assert done.returncode == 0, done.stdout + done.stderr
    first, second = re.findall(r"^hello from (\S+)$", done.stdout, re.MULTILINE)
    assert first != second
    assert '"level":"error"' not in done.stdout
