import sys; sys.path.insert(0,'/tmp/prod-probe')
from probe import judge
full={"http_status":200,"quota":{"remaining":5,"blocked":True},"ledger_rows":[{"tokens_total":10}],
"logs":["router_ctx caller=keeper recall hit id=x"],"router_rows":[{"id":1}],"flags":{"usage_ledger":True}}
assert judge(full)["verdict"]=="PASS"  # happy L2+L3
assert judge({"http_status":200})["verdict"]=="UNKNOWN"  # 200 alone
bad=dict(full,quota={"remaining":5,"blocked":False}); assert judge(bad)["verdict"]=="FAIL"  # direction inverted
assert judge(dict(full,quota={"remaining":10,"blocked":True}))["verdict"]=="PASS"  # boundary
assert judge(dict(full,quota={"remaining":11,"blocked":True}))["verdict"]=="FAIL"  # boundary+1
assert judge({})["verdict"]=="UNKNOWN" and judge({})["missing"]  # missing!=0
print("6/6 PASS")
