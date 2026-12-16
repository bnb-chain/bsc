"""Run at repository root after staging the port. Checks only added Go logic."""
import collections
import re
import subprocess
import sys

BASE = "c40b2cda0287918a5c8731c95efef7f4e0cd8f72"
# Keep the existing BSC payload switch, including its legacy Bogota case.
# Enumerating versions for display/encoding does not select frame capability.
DISALLOWED = re.compile(
    r"\b(?:IsBogota|BogotaTime)\b|\bforks\.Bogota\b"
    r"|(?:[<>]=?\s*forks\.\w+|\bforks\.\w+\s*[<>]=?)"
)


def violations(diff):
    path = ""
    removed = collections.Counter()
    for line in diff.splitlines():
        if line.startswith("+++ b/"):
            path = line[6:]
        elif line.startswith("@@ "):
            number = int(re.search(r"\+(\d+)", line)[1])
            removed.clear()
        elif line.startswith("-") and not line.startswith("--- "):
            removed.update(DISALLOWED.findall(line[1:].partition("//")[0]))
        elif line.startswith("+"):
            code = line[1:].partition("//")[0]
            for token in DISALLOWED.findall(code):
                if not removed[token]:
                    yield f"{path}:{number}: check explicit PtolemyII activation: {code.strip()}"
                    break
                removed[token] -= 1
            number += 1


if __name__ == "__main__":
    patch = subprocess.check_output(
        ["git", "diff", "--no-color", "--no-ext-diff", "--unified=0", BASE, "--",
         "*.go", ":!*_test.go", ":!tests/**"],
        text=True,
    )
    errors = list(violations(patch))
    for error in errors:
        print(error, file=sys.stderr)
    sys.exit(bool(errors))
