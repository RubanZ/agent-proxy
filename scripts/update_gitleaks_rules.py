#!/usr/bin/env python3
"""Convert gitleaks.toml into core/internal/secrets/gitleaks.json (Python 3.11+).

    curl -sLO https://raw.githubusercontent.com/gitleaks/gitleaks/<tag>/config/gitleaks.toml
    python3 scripts/update_gitleaks_rules.py gitleaks.toml <tag>
"""
import json, pathlib, sys, tomllib

source, version = sys.argv[1:]
config = tomllib.loads(pathlib.Path(source).read_text(encoding="utf-8"))


def allow(lists):
    """A note has no path: lists about paths do not apply."""
    out = []
    for a in lists:
        if a.get("condition") == "AND" and a.get("paths"):
            continue
        a = {k: a[k] for k in ("regexTarget", "regexes", "stopwords") if a.get(k)}
        if a.get("regexes") or a.get("stopwords"):
            out.append(a)
    return out


rules = []
for r in config["rules"]:
    if r.get("path") or not r.get("regex"):
        continue
    rules.append({"id": r["id"], "regex": r["regex"], "keywords": [k.lower() for k in r.get("keywords", [])],
                  **{k: r[k] for k in ("entropy", "secretGroup") if r.get(k)},
                  **({"allow": allow(r["allowlists"])} if allow(r.get("allowlists", [])) else {})})
target = pathlib.Path(__file__).resolve().parent.parent / "core/internal/secrets/gitleaks.json"
body = ",\n".join(json.dumps(r, ensure_ascii=False, separators=(",", ":")) for r in rules)
target.write_text('{"version":%s,"allow":%s,"rules":[\n%s\n]}\n' % (
    json.dumps(version), json.dumps(allow([config["allowlist"]]), ensure_ascii=False, separators=(",", ":")), body), encoding="utf-8")
print(len(rules), "rules,", target.stat().st_size, "bytes")
