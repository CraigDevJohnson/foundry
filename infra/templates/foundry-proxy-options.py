#!/usr/bin/env python3
"""Check or repair Foundry's options for the host's reverse proxy."""

import argparse
import json
import os
import stat
import sys
import tempfile


PROXY_OPTIONS = {"proxyPort": 443, "proxySSL": True, "sslCert": None, "sslKey": None}


def matches(options):
    # JSON true and the number 1 compare equal in Python. Foundry needs true.
    return options.get("proxySSL") is True and all(
        options.get(key) == value for key, value in PROXY_OPTIONS.items()
    )


def replace_options(path, options, original):
    fd, temporary = tempfile.mkstemp(prefix="options.json.", dir=os.path.dirname(path) or ".")
    try:
        with os.fdopen(fd, "w", encoding="utf-8") as target:
            json.dump(options, target, indent=2)
            target.write("\n")
            os.fchown(target.fileno(), original.st_uid, original.st_gid)
            os.fchmod(target.fileno(), stat.S_IMODE(original.st_mode))
        os.replace(temporary, path)
    except BaseException:
        os.unlink(temporary)
        raise


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("action", choices=("check", "repair"))
    parser.add_argument("path")
    args = parser.parse_args()

    # The file lives in a directory owned by foundry. Inspect the opened
    # descriptor, refuse symlinks, and avoid blocking on a non-regular file.
    fd = os.open(args.path, os.O_RDONLY | os.O_NOFOLLOW | os.O_NONBLOCK)
    with os.fdopen(fd, encoding="utf-8") as source:
        original = os.fstat(source.fileno())
        if not stat.S_ISREG(original.st_mode):
            raise ValueError("options.json must be a regular file")
        options = json.load(source)
    if not isinstance(options, dict):
        raise ValueError("options.json must contain a JSON object")

    configured = matches(options)
    if args.action == "check":
        return 0 if configured else 1
    if configured:
        print("unchanged")
    else:
        options.update(PROXY_OPTIONS)
        replace_options(args.path, options, original)
        print("changed")
    return 0


if __name__ == "__main__":
    try:
        sys.exit(main())
    except (OSError, ValueError) as error:
        sys.exit(f"foundry-proxy-options: {error}")
