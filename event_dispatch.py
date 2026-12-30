# super-2: two-level filter (topic prefix -> predicate), batching, direct subscription passthrough
class Dispatcher:
    def __init__(self, batch_size=10):
        self.subs=[]; self.batch_size=batch_size; self.pending=[]
    def subscribe(self, topic_prefix, predicate, handler, direct=False):
        self.subs.append((topic_prefix,predicate,handler,direct))
    def publish(self, event):
        delivered=[]
        for prefix,pred,handler,direct in self.subs:
            if not event["topic"].startswith(prefix): continue  # level1
            if pred and not pred(event): continue               # level2
            if direct:
                handler([event]); delivered.append(event["id"])
            else:
                self.pending.append((handler,event))
        if len(self.pending)>=self.batch_size: delivered+=self.flush()
        return delivered
    def flush(self):
        by={}
        for h,e in self.pending: by.setdefault(id(h),(h,[]))[1].append(e)
        self.pending=[]; out=[]
        for h,evs in by.values(): h(evs); out+=[e["id"] for e in evs]
        return out

def run_cli(payload, out):
    """Production caller: JSON event list -> delivered ids line."""
    import json as _json
    delivered=[]
    sink=lambda evs: delivered.extend(e["id"] for e in evs)
    d=Dispatcher(batch_size=2)
    d.subscribe("task.", lambda e:e.get("prio")=="P0", sink, direct=True)
    d.subscribe("task.", None, sink)
    for event in _json.loads(payload): d.publish(event)
    d.flush()
    out.write("event_dispatch delivered="+_json.dumps(delivered)+"\n")
    return 0

if __name__=="__main__":
    import sys
    raise SystemExit(run_cli(sys.stdin.read(), sys.stdout))
