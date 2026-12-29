# trunk-gate-11 一键演练包 2026-12-28
红绿蓝：场景冻结 then_hash de44a093（SCENARIOS.md sha256 前8）
红：runner 缺失 test 5 FAIL rc=1，test blob 6f04ffc3 冻结
绿：runner.py 三演练假根真路径（坏 pin 回滚/冲突 merge 踢红/revert 恢复）5/5 PASS
蓝：抽 init_repo 去重，测不改 5/5 PASS
冒烟：runner.py all 三演练 rc=0 overall=PASS；--prod 只打印 dry 清单
blocked：CAS/生产真行本侧无凭据+禁 SSH；successor 持 ssh+凭据 session 新端
8.221.108.244 生产窗跑 --prod 清单三演练回填真行+回滚，截止 2026-12-31 18:00。
本地绿不算 deliverable，UNKNOWN 不填 0。术语 session。
