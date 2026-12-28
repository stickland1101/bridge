import sys; sys.path.insert(0,'scripts')
from base_replay import check_envelope
good={"row_id":"x","base_sha":"abc123","head_sha":"def456","then_hash":"t1","ci":{"run_id":1}}
assert check_envelope(good)==[]
assert "missing base_sha" in check_envelope({"row_id":"x"})
assert "base==head" in check_envelope({**good,"head_sha":"abc123"})
print("base_replay tests PASS")
