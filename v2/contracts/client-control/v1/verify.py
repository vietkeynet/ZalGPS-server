"""Check the review-draft schema and synthetic cases. No network or database."""
import json
from pathlib import Path

from jsonschema import Draft202012Validator, validators

ROOT = Path(__file__).resolve().parent
schema = json.loads((ROOT / "config-revision.schema.json").read_text())
cases = json.loads((ROOT / "config-cases.json").read_text())
Draft202012Validator.check_schema(schema)
# JSON Schema normally accepts 1.0 as integer; this contract requires exact
# integer representation to match Python/Dart validators.
exact = Draft202012Validator.TYPE_CHECKER.redefine("integer", lambda checker, value: type(value) is int)
validator = validators.extend(Draft202012Validator, type_checker=exact)(schema)
for case in cases:
    payload = case["payload"]
    accepted = validator.is_valid(payload) and payload["revision"] > case["currentRevision"]
    if accepted != case["accepted"]:
        raise AssertionError(case["name"])
print(f"{len(cases)}/{len(cases)} synthetic configuration cases PASS")
