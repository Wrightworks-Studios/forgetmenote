#!/usr/bin/env python3
"""Install only this companion into Google Antigravity's plugin folder. No authentication."""
import argparse
import hashlib
import json
import os
from pathlib import Path
import re
import shutil
import tempfile

BASE_FILES = {
    "plugin.json",
    "mcp_config.json",
    "skills/forgetmenote-workspace/SKILL.md",
    "skills/port-artifact/SKILL.md",
    "instance.json",
    "README.md",
    "install.py",
    "assets/icon.png",
}
HOOK_FILES = {"hooks.json", "hooks/memory.sh"}


def unique_object(pairs):
    result = {}
    for key, value in pairs:
        if key in result:
            raise ValueError("Duplicate JSON key: " + key)
        result[key] = value
    return result


def read_json(path):
    return json.loads(path.read_text(), object_pairs_hook=unique_object)


def safe_path(path):
    for part in (path, *path.parents):
        if part.is_symlink():
            raise ValueError("Refusing symlink: " + str(part))


def inventory(root):
    safe_path(root)
    files = set()
    for path in root.rglob("*"):
        safe_path(path)
        if path.is_file():
            files.add(path.relative_to(root).as_posix())
        elif not path.is_dir():
            raise ValueError("Not a regular package file: " + str(path))
    if files not in (BASE_FILES, BASE_FILES | HOOK_FILES):
        raise ValueError("Package has missing or unexpected files; use a fresh download")
    return files


def validate_package(root, allow_legacy=False):
    files = inventory(root)
    instance = read_json(root / "instance.json")
    identifier, origin, endpoint = instance["id"], instance["origin"], instance["endpoint"]
    digest = hashlib.sha256(origin.encode()).hexdigest()[:16]
    if (not re.fullmatch(r"forgetmenote-[0-9a-f]{16}", identifier)
            or identifier != "forgetmenote-" + digest
            or endpoint != origin + "/mcp"):
        raise ValueError("Invalid instance identity")
    plugin_id = "fmn-" + digest
    plugin_name = read_json(root / "plugin.json").get("name")
    if plugin_name != plugin_id and not (allow_legacy and plugin_name == identifier):
        raise ValueError("Plugin identity does not match instance")
    servers = read_json(root / "mcp_config.json").get("mcpServers")
    if not isinstance(servers, dict) or len(servers) != 1:
        raise ValueError("Expected exactly one MCP server in mcp_config.json")
    server_name, server = next(iter(servers.items()))
    if not allow_legacy and server_name != "mcp":
        raise ValueError("Unexpected Antigravity MCP server key")
    if not isinstance(server, dict) or server.get("url") != endpoint:
        raise ValueError("MCP endpoint does not match instance")
    return files, plugin_id, identifier, origin


def install(source, home, uninstall=False):
    # Canonicalize the chosen roots (macOS /var is an OS alias). Links inside
    # either root are still refused before reading or changing package files.
    if source.is_symlink() or home.is_symlink():
        raise ValueError("Package and home directories must not be symlinks")
    source, home = source.resolve(), home.resolve()
    files, plugin_id, legacy_id, origin = validate_package(source)
    plugins_dir = home / ".gemini" / "config" / "plugins"
    target = plugins_dir / plugin_id
    legacy = plugins_dir / legacy_id
    safe_path(target)
    safe_path(legacy)
    plugins_dir.mkdir(parents=True, exist_ok=True)
    lock = plugins_dir / ".forgetmenote-install.lock"
    fd = os.open(lock, os.O_CREAT | os.O_EXCL | os.O_WRONLY, 0o600)
    os.close(fd)
    stage = backup = None
    try:
        if target.exists():
            _, installed_id, installed_legacy, installed_origin = validate_package(target)
            if installed_id != plugin_id or installed_legacy != legacy_id or installed_origin != origin:
                raise ValueError("Conflicting installed package; existing files were not changed")
        if legacy.exists():
            _, installed_id, installed_legacy, installed_origin = validate_package(legacy, allow_legacy=True)
            if installed_id != plugin_id or installed_legacy != legacy_id or installed_origin != origin:
                raise ValueError("Conflicting legacy package; existing files were not changed")
        if uninstall:
            removed = False
            if target.exists():
                shutil.rmtree(target)
                removed = True
            if legacy.exists():
                shutil.rmtree(legacy)
                removed = True
            if removed:
                return ("Removed " + plugin_id
                        + ". Other plugins, settings, and OAuth credentials were preserved.")
            return "Plugin " + plugin_id + " is not installed. Nothing was changed."
        if source.resolve() in (target.resolve(), legacy.resolve()):
            raise ValueError("Install from a separate extracted download directory")
        stage = Path(tempfile.mkdtemp(prefix=plugin_id + "-", dir=plugins_dir))
        for name in sorted(files):
            path = stage / name
            path.parent.mkdir(parents=True, exist_ok=True)
            shutil.copyfile(source / name, path)
        if target.exists():
            backup = Path(tempfile.mkdtemp(prefix=plugin_id + "-previous-", dir=plugins_dir))
            backup.rmdir()
            target.rename(backup)
        try:
            stage.rename(target)
            stage = None
        except Exception:
            if stage is None and target.exists():
                shutil.rmtree(target)
            if backup is not None:
                backup.rename(target)
                backup = None
            raise
        if backup is not None:
            shutil.rmtree(backup)
        if legacy.exists():
            shutil.rmtree(legacy)
        return ("Installed " + plugin_id
                + ". Open Customizations in Antigravity and sign in to its MCP connection.")
    finally:
        if stage is not None:
            shutil.rmtree(stage)
        lock.unlink()


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("action", choices=("install", "uninstall"))
    parser.add_argument("--home", type=Path, default=Path.home(), help="User home (default: your home directory)")
    args = parser.parse_args()
    try:
        print(install(Path(__file__).absolute().parent, args.home.absolute(), args.action == "uninstall"))
    except (OSError, ValueError, KeyError, TypeError) as error:
        parser.exit(1, "Cannot change companion installation: " + str(error) + "\n")


if __name__ == "__main__":
    main()
