# ci-1 scenarios extracted verbatim from test_ready2.py on
# feat/ci-1-greengate-fast-20261229 (shared file, assertions unchanged);
# only the local sys.path hack and super-2 section dropped.
from greengate_fast import affected, shards, estimate_seconds

pm={"internal/verdict/":"verdict","internal/taskshadow/":"taskshadow","cmd/":"cmd"}
assert affected(["internal/verdict/v.go","README.md"],pm)==["verdict"]
assert shards(["a","b","c","d","e"],cached={"a"})==[["b"],["c"],["d"],["e"]]
assert estimate_seconds(8)==40 and estimate_seconds(0)==0
assert estimate_seconds(32)<180
