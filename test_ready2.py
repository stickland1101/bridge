import sys; sys.path.insert(0,'/home/hatch/workspace/tmp-ready2')
from event_dispatch import Dispatcher
from greengate_fast import affected, shards, estimate_seconds
# super-2 scenarios
got=[]; batched=[]
d=Dispatcher(batch_size=2)
d.subscribe("task.", lambda e:e.get("prio")=="P0", lambda evs: got.extend(e["id"] for e in evs), direct=True)
d.subscribe("task.", None, lambda evs: batched.extend(e["id"] for e in evs))
d.publish({"id":1,"topic":"task.done","prio":"P0"})
d.publish({"id":2,"topic":"task.done","prio":"P2"})
d.publish({"id":3,"topic":"other.x","prio":"P0"})
assert got==[1], got
assert batched==[1,2], batched  # batch flush at 2, other.x filtered level1
# ci-1 scenarios
pm={"internal/verdict/":"verdict","internal/taskshadow/":"taskshadow","cmd/":"cmd"}
assert affected(["internal/verdict/v.go","README.md"],pm)==["verdict"]
assert shards(["a","b","c","d","e"],cached={"a"})==[["b"],["c"],["d"],["e"]]
assert estimate_seconds(8)==40 and estimate_seconds(0)==0
assert estimate_seconds(32)<180
print("SMOKE-OK")
