#!/usr/bin/env python3
"""Refuse a tool, image or package the release would fetch without a recorded checksum."""
import hashlib
import json
import re
import sys
import tomllib
from pathlib import Path

ROOT = Path(__file__).resolve().parent.parent
RELEASE_PLATFORM = "linux-x64"
PINNED_IMAGE = re.compile(r"^[^\s@]+:[^\s@]+@sha256:[a-f0-9]{64}$")
CHECKSUM = re.compile(r"^sha256:[a-f0-9]{64}$")


def mise_problems(root):
    config = tomllib.loads((root / "mise.toml").read_text())
    lock = tomllib.loads((root / "mise.lock").read_text())
    if config.get("tool_config", {}).get("locked") is not True:
        yield "mise.toml does not set tool_config.locked, so mise installs a tool mise.lock does not record"
    for name, wanted in config["tools"].items():
        entries = [entry for entry in lock["tools"].get(name, []) if entry["version"] == wanted]
        if not entries:
            yield f"mise.lock does not record {name} {wanted}"
            continue
        yield from (f"{name} {wanted}: {problem}" for problem in entry_problems(root, entries[0]))


def entry_problems(root, entry):
    backend = entry["backend"].split(":", 1)[0]
    if backend == "go":
        return
    if backend == "npm":
        graph = entry.get("aube")
        if graph is None:
            yield "mise.lock points at no dependency graph, so its dependencies are resolved anew on every install"
            return
        recorded = (root / graph["path"] / "aube-lock.yaml").read_bytes()
        if graph["digest"] != "sha256:" + hashlib.sha256(recorded).hexdigest():
            yield f"{graph['path']} does not match the digest in mise.lock"
        return
    if not CHECKSUM.match(entry.get(f"platforms.{RELEASE_PLATFORM}", {}).get("checksum", "")):
        yield f"mise.lock has no sha256 for {RELEASE_PLATFORM}"


def workflow_problems(root):
    files = [*(root / ".github/workflows").glob("*.yml"), *(root / ".github/actions").glob("*/action.yml")]
    for path in sorted(files):
        name = path.relative_to(root)
        for line in path.read_text().splitlines():
            if re.search(r"\bnpx\s|\bnpm (install|i|exec)\b", line):
                yield f"{name} installs from npm without a lockfile: {line.strip()}"
            image = re.match(r"\s*(?:container|image): *([^\s#{$]\S*)\s*$", line)
            if image and "/" in image[1] and not PINNED_IMAGE.match(image[1]):
                yield f"{name} runs {image[1]}, which names no digest"


def publisher_problems(root):
    script = (root / "scripts/release.sh").read_text()
    for variable, use in (
        ("buildkit_image", '--driver-opt "image=$buildkit_image"'),
        ("sbom_generator", '--sbom="generator=$sbom_generator"'),
    ):
        value = re.search(rf"^{variable}=(\S+)$", script, re.M)
        if value is None or not PINNED_IMAGE.match(value[1]) or use not in script:
            yield f"scripts/release.sh does not build with a {variable} pinned by digest"
    if "docker/setup-qemu-action" in (root / ".github/workflows/release.yml").read_text():
        workflow = (root / ".github/workflows/release.yml").read_text()
        step = workflow.split("docker/setup-qemu-action", 1)[1].split("- name:", 1)[0]
        if not re.search(r"image: \S+@sha256:[a-f0-9]{64}", step):
            yield ".github/workflows/release.yml registers QEMU from an image that names no digest"


def release_config_problems(root):
    lock = json.loads((root / "scripts/release-config/package-lock.json").read_text())
    for name, package in lock["packages"].items():
        if not name.startswith("node_modules/") or package.get("link"):
            continue
        if not package.get("integrity", "").startswith("sha512-"):
            yield f"scripts/release-config: {name} has no sha512 integrity"
        if not package.get("resolved", "").startswith("https://registry.npmjs.org/"):
            yield f"scripts/release-config: {name} does not come from registry.npmjs.org"
        if package.get("hasInstallScript"):
            yield f"scripts/release-config: {name} wants to run an install script"


def main():
    problems = [
        problem
        for check in (mise_problems, workflow_problems, publisher_problems, release_config_problems)
        for problem in check(ROOT)
    ]
    for problem in problems:
        print(problem, file=sys.stderr)
    if problems:
        return 1
    print("Every tool, image and package the release fetches has a recorded checksum")
    return 0


if __name__ == "__main__":
    sys.exit(main())
