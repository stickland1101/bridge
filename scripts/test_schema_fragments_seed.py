import json, os, sys
sys.path.insert(0, os.path.dirname(os.path.abspath(__file__)))
import schema_collision_gate as gate
ROOT=os.path.join(os.path.dirname(os.path.abspath(__file__)),"..")
def load():
    with open(os.path.join(ROOT,".trunk","schema-fragments.json")) as f: return json.load(f)
def test_seed_structural_and_pass():
    doc=load(); assert gate._structural_error(doc) is None
    name,viol,merged=gate.judge(doc); assert name=="PASS" and not viol, viol
    assert "envelope" in merged
def test_seed_scenarios():
    doc=load(); names={s["name"] for s in doc["schemas"]}
    assert {"envelope","task_row"} <= names  # happy
    bad={"schemas":[],"entries":[]}; assert gate._structural_error(bad)  # boundary/error
    coll={"schemas":doc["schemas"]+[{"name":"envelope","schema_version":2,"fields":{}}],"entries":[]}
    assert gate.judge(coll)[0]=="FAIL"  # regression collision
if __name__=="__main__":
    test_seed_structural_and_pass(); test_seed_scenarios(); print("seed ok")
