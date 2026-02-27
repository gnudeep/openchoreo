#!/usr/bin/env python3
import sys
from pathlib import Path

try:
    import yaml
except Exception:
    print("ERROR: PyYAML is required. Install with: pip3 install pyyaml", file=sys.stderr)
    sys.exit(1)

RULE = "!has(self.forEach) || has(self.var)"


def strip_invalid(obj):
    if isinstance(obj, dict):
        if "x-kubernetes-validations" in obj:
            obj["x-kubernetes-validations"] = [
                v for v in obj["x-kubernetes-validations"]
                if v.get("rule") != RULE
            ]
            if not obj["x-kubernetes-validations"]:
                obj.pop("x-kubernetes-validations", None)
        for v in obj.values():
            strip_invalid(v)
    elif isinstance(obj, list):
        for v in obj:
            strip_invalid(v)


def main():
    if len(sys.argv) != 2:
        print("Usage: patch_openchoreo_crds.py <crd-directory>", file=sys.stderr)
        sys.exit(1)

    crd_dir = Path(sys.argv[1])
    if not crd_dir.is_dir():
        print(f"ERROR: {crd_dir} is not a directory", file=sys.stderr)
        sys.exit(1)

    yamls = list(crd_dir.glob("*.yaml")) + list(crd_dir.glob("*.yml"))
    if not yamls:
        print(f"No YAML files found in {crd_dir}", file=sys.stderr)
        sys.exit(1)

    changed = 0
    for path in yamls:
        with path.open() as f:
            doc = yaml.safe_load(f)
        before = yaml.safe_dump(doc, sort_keys=False)
        strip_invalid(doc)
        after = yaml.safe_dump(doc, sort_keys=False)
        if before != after:
            with path.open("w") as f:
                f.write(after)
            changed += 1

    print(f"Patched {changed} file(s) in {crd_dir}")


if __name__ == "__main__":
    main()
