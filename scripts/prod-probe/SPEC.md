# prod-probe reuse-7/super-1 真行探针规格
输入 evidence JSON: http_status, quota{remaining,blocked}, ledger_rows[], logs[], router_rows[], flags{}
判读: PASS=L2(ledger_rows+router_rows+flag回读)+L3(router_ctx caller=日志+recall hit/miss)全齐且quota方向remaining<=10熔断一致; FAIL=任一矛盾(quota方向反转等); UNKNOWN=缺证据(200单独永不PASS,缺失不填0)
部署train后主会话在新端采集evidence喂probe.py, verdict PASS才done。
