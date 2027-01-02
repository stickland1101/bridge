import json, pathlib
root = pathlib.Path(__file__).resolve().parents[2]
contract = json.loads((root/"contracts/data-api/contract.json").read_text())
fixtures = json.loads((root/"contracts/data-api/fixtures.json").read_text())
golden = json.loads((root/"contracts/data-api/golden.json").read_text())
assert contract["endpoint"] == "POST /v1/data"
for c in fixtures:
    for f in ("name","owner","kind","op","idempotency_key","items","grant","audit_up","surface","seen_keys"):
        assert f in c, (c.get("name"), f)
    assert golden[c["name"]]["code"] in contract["codes"]
print("data_api_contract_ok=true cases=%d" % len(fixtures))
