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

spec = json.loads((ROOT / "openapi.json").read_text())
schemas = spec["components"]["schemas"]
assert schemas["ConfigRevision"] == {k: v for k, v in schema.items() if k not in ("$schema", "title")}
for item in schemas.values():
    Draft202012Validator.check_schema(item)
api_cases = json.loads((ROOT / "api-cases.json").read_text())
for case in api_cases:
    check = validators.extend(Draft202012Validator, type_checker=exact)(
        schemas[case["schema"]], format_checker=Draft202012Validator.FORMAT_CHECKER)
    assert check.is_valid(case["payload"]) == case["accepted"], case["name"]
operations = set()
for path, methods in spec["paths"].items():
    for method, operation in methods.items():
        assert operation["operationId"] not in operations
        operations.add(operation["operationId"])
        expected = [] if path == "/v2/client/enroll" else [
            {"operatorBearer" if path.startswith("/v2/management/") else "installationBearer": []}]
        assert operation["security"] == expected, path
        for status, response in operation["responses"].items():
            assert response["headers"]["Cache-Control"]["schema"]["const"] == "no-store"
            if status == "204":
                assert "content" not in response
def check_refs(node):
    if isinstance(node, dict):
        if "$ref" in node:
            assert node["$ref"].startswith("#/components/schemas/")
            assert node["$ref"].split("/")[-1] in schemas
        for value in node.values():
            check_refs(value)
    elif isinstance(node, list):
        for value in node:
            check_refs(value)
check_refs(spec)
print(f"{len(api_cases)}/{len(api_cases)} API payload cases PASS; {len(operations)} operation security/ref checks PASS")
