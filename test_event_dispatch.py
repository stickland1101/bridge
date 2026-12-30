# super-2 scenarios extracted verbatim from test_ready2.py on
# feat/super-2-event-dispatch-20261229 (shared file, assertions unchanged);
# only the local sys.path hack and ci-1 section dropped.
from event_dispatch import Dispatcher

got=[]; batched=[]
d=Dispatcher(batch_size=2)
d.subscribe("task.", lambda e:e.get("prio")=="P0", lambda evs: got.extend(e["id"] for e in evs), direct=True)
d.subscribe("task.", None, lambda evs: batched.extend(e["id"] for e in evs))
d.publish({"id":1,"topic":"task.done","prio":"P0"})
d.publish({"id":2,"topic":"task.done","prio":"P2"})
d.publish({"id":3,"topic":"other.x","prio":"P0"})
assert got==[1], got
assert batched==[1,2], batched  # batch flush at 2, other.x filtered level1

# S4 wiring: CLI caller smoke (red until __main__/run_cli lands)
import io, json as _json
from event_dispatch import run_cli
_out=io.StringIO()
_rc=run_cli(_json.dumps([{"id":1,"topic":"task.done","prio":"P0"},{"id":2,"topic":"task.done","prio":"P2"},{"id":3,"topic":"other.x","prio":"P0"}]), _out)
assert _rc==0, _rc
_line=_out.getvalue().strip()
assert _line.startswith("event_dispatch delivered="), _line
assert _json.loads(_line.split("=",1)[1])==[1,1,2], _line  # direct 1 + batch flush [1,2]
