import os, sys, tempfile
sys.path.insert(0, os.path.dirname(__file__))
import registry as R
c=R.db(tempfile.mktemp())
R.register(c,{"name":"f1","owner":"o","state":"shadow"},now=1000)
try: R.transition(c,"f1","enforce",now=1001); assert False
except SystemExit: pass
try: R.transition(c,"f1","canary",now=1001); assert False  # no evidence
except SystemExit: pass
R.transition(c,"f1","canary",evidence="run:1",now=1002)
R.transition(c,"f1","enforce",evidence="run:2",now=1003)
exp=R.expire_scan(c,now=1003+16*86400); assert exp and exp[0]["p0"], exp
R.transition(c,"f1","cleaned",now=1004)
assert not R.expire_scan(c,now=1004+99*86400)
print("PASS 6/6")
