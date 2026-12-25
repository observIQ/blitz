"""Generate the Python code for the .proto files that plugins need.

With --check, write nothing and fail when the committed code is out of date.
"""

import re
import sys
import tempfile
from importlib.resources import files
from pathlib import Path

from grpc_tools import protoc

SDK = Path(__file__).resolve().parents[1]
PROTO = SDK.parents[1] / "proto"
TARGET = SDK / "src" / "blitz_plugin" / "proto"
# What the SDK and Blitz exchange. It has no push adapters, so blitz.push.v1 is not here.
PACKAGES = ("environment", "flow", "plugin")


def generate(target: Path) -> None:
    """Write the code for the .proto files of PACKAGES to target."""
    target.mkdir(parents=True, exist_ok=True)
    sources = sorted(
        str(path.relative_to(PROTO))
        for name in PACKAGES
        for path in (PROTO / "blitz" / name).rglob("*.proto")
    )
    well_known = files("grpc_tools") / "_proto"
    options = [f"-I{PROTO}", f"-I{well_known}", f"--python_out={target}", f"--pyi_out={target}"]
    if protoc.main(["protoc", *options, *sources]) != 0:
        sys.exit("protoc failed")
    # Only the plugin interface has a service.
    if (
        protoc.main(["protoc", *options[:2], f"--grpc_python_out={target}", "blitz/plugin/v1/plugin.proto"])
        != 0
    ):
        sys.exit("protoc failed")
    # protoc imports by the path of the .proto file. The code lives inside this
    # package instead, so that it does not claim the name "blitz" for itself.
    for path in target.rglob("*.py*"):
        code = re.sub(
            r"^from blitz\.", "from blitz_plugin.proto.blitz.", path.read_text(), flags=re.MULTILINE
        )
        path.write_text(code)


def contents(root: Path) -> dict[str, str]:
    """Return the text of every generated file under root."""
    return {
        str(path.relative_to(root)): path.read_text()
        for path in sorted(root.rglob("*_pb2*.py*"))
        if path.suffix in (".py", ".pyi")
    }


def main() -> None:
    """Run the script."""
    with tempfile.TemporaryDirectory() as directory:
        fresh_root = Path(directory)
        generate(fresh_root)
        fresh = contents(fresh_root)
    committed = contents(TARGET)
    if "--check" in sys.argv[1:]:
        stale = sorted(
            name for name in fresh.keys() | committed.keys() if fresh.get(name) != committed.get(name)
        )
        if stale:
            sys.exit("Out of date, run scripts/generate_proto.py and commit the result:\n" + "\n".join(stale))
        return
    for name in committed.keys() - fresh.keys():
        (TARGET / name).unlink()
    for name, code in fresh.items():
        path = TARGET / name
        path.parent.mkdir(parents=True, exist_ok=True)
        path.write_text(code)


if __name__ == "__main__":
    main()
