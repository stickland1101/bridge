# keeper1903 seed owner 具名 + CAS 落位包 场景表（冻结）
术语 session。本地禁 SSH，真行 L2+L3 才 done；本包只产落位就绪句柄，不伪造 owner、不假推。
| # | Given | When | Then |
|---|---|---|---|
| S1 | seed 7 行 owner=main-session，无 assignments | validate | BLOCKED 逐行点名 7 个，patched=None |
| S2 | assignments 含 placeholder/generic owner(main-session/keeper/tbd/*-session) 或缺 deadline | validate | BLOCKED 点名该行，不接受改名充具名 |
| S3 | assignments 全为 session:<id> 或 person:<name> 且 deadline ISO 日期 | apply | patched seed owner 全替换，其余字段逐字不变，placeholder=0 |
| S4 | CAS 包清单含 trunk-gate-4/plan-5e89ab08/plan-6a5cd1cf 文件+sha，流量 2.580/10G 拉取估算 0.8G | build plan | READY 仅当 owner 齐+凭据标记有；命令含 land_beta verify、禁 force、拉前预算 |
| S5 | 拉取估算超剩余 7.420G 或文件 sha 不符 | build plan | BLOCKED 点名，不生成可执行落位步 |
| S6 | CLI 无 assignments | smoke | rc=2 输出 BLOCKED+7 行；带齐全夹具 rc=0 |
蓝步：placeholder 判定单表、owner 格式单正则、包清单表驱动，测冻结不改。
