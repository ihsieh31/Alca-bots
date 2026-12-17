#!/usr/bin/env python3
"""Render M1's macOS deployment inputs in a new, private staging directory."""
import argparse
import json
import os
from pathlib import Path
import plistlib
import stat
from urllib.parse import urlsplit

# Keep in sync with host/helper_darwin.go: per-member workers use this path.
ALCA_ROOT = "/Library/Application Support/Alca"
HELPER_SOCKET = "/var/run/alca/helper.sock"
SERVICES = {"dev.alca.alcad", "dev.alca.helper"}


def uid(text):
    try:
        result = int(text, 10)
    except ValueError as exc:
        raise argparse.ArgumentTypeError("must be a numeric uid/gid") from exc
    if not 0 < result < 2**32:
        raise argparse.ArgumentTypeError("must be a non-root 32-bit uid/gid")
    return result


def absolute(text):
    path = Path(text)
    if not path.is_absolute() or path == Path("/") or ".." in path.parts or any(ord(c) < 32 for c in text):
        raise argparse.ArgumentTypeError("must be an absolute, non-root path")
    return str(path)


def origin(text):
    parsed = urlsplit(text)
    if (parsed.scheme != "https" or not parsed.hostname or parsed.username or parsed.password
            or parsed.path not in {"", "/"} or parsed.query or parsed.fragment
            or any(ord(c) <= 32 for c in text)):
        raise argparse.ArgumentTypeError("must be the HTTPS origin with no path, credentials, or query")
    return text.rstrip("/")


def substitute(value, replacements):
    if isinstance(value, str):
        for old, new in replacements.items():
            value = value.replace(old, new)
        if "{{" in value or "}}" in value:
            raise ValueError("unresolved launchd template parameter")
    elif isinstance(value, list):
        return [substitute(v, replacements) for v in value]
    elif isinstance(value, dict):
        return {k: substitute(v, replacements) for k, v in value.items()}
    return value


def render(args):
    template_dir = Path(args.templates)
    replacements = {"{{ALCA_ROOT}}": ALCA_ROOT, "{{ALCA_DATA}}": args.data_dir,
                    "{{SERVICE_UID}}": str(args.service_uid), "{{ADMIN_GID}}": str(args.admin_gid)}
    contents = {}
    for label in sorted(SERVICES):
        template = template_dir / (label + ".plist.tmpl")
        if not stat.S_ISREG(template.lstat().st_mode):
            raise ValueError("launchd template must be a regular file")
        plist = substitute(plistlib.loads(template.read_bytes()), replacements)
        if plist.get("Label") != label:
            raise ValueError("unexpected launchd service label")
        contents[label + ".plist"] = plistlib.dumps(plist, sort_keys=False)
    config = {
        "listen": "127.0.0.1:7800", "public_origin": args.origin, "data_dir": args.data_dir,
        "helper_socket": HELPER_SOCKET, "claude_bin": args.claude_bin, "service_uid": args.service_uid,
        "admin_gid": args.admin_gid, "max_concurrent_runs": 6, "shutdown_seconds": 30,
    }
    contents["alca.toml"] = "".join(
        f"{key} = {json.dumps(value, ensure_ascii=False)}\n" for key, value in config.items()
    ).encode("utf-8")

    out = Path(args.output)
    out.mkdir(mode=0o700)  # no existing-directory writes
    try:
        for filename, content in contents.items():
            fd = os.open(out / filename, os.O_CREAT | os.O_EXCL | os.O_WRONLY, 0o600)
            with os.fdopen(fd, "wb") as stream:
                stream.write(content)
    except BaseException:
        for filename in contents:
            (out / filename).unlink(missing_ok=True)
        out.rmdir()
        raise


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--templates", default=Path(__file__).resolve().parent.parent / "deploy")
    parser.add_argument("--output", required=True, help="new staging directory")
    parser.add_argument("--origin", required=True, type=origin)
    parser.add_argument("--data-dir", required=True, type=absolute)
    parser.add_argument("--claude-bin", required=True, type=absolute)
    parser.add_argument("--service-uid", required=True, type=uid)
    parser.add_argument("--admin-gid", required=True, type=uid)
    args = parser.parse_args()
    try:
        render(args)
    except (OSError, ValueError) as error:
        parser.exit(1, f"{error}\n")


if __name__ == "__main__":
    main()
