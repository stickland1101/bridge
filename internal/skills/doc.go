// Package skills 是 bridge 拥有的 skill 注册表：把控制面/项目内的
// SKILL.md 目录扫成结构化记录，并据此产出三样东西——
//
//  1. A2A AgentCard 的 skills[] 声明（广告，不是代码）；
//  2. 租约就绪时的重装 manifest（skill 内容 + mcp.json，逻辑路径 + sha256）；
//  3. 待同步配置清单（skills / mcp.json 归本包；auth.json / models.json /
//     settings.json 仍归 internal/piauth，本包只登记不搬运）。
//
// 名词边界（设计 §3.4 / 研究报告 §4b）：
//
//	AgentSkill（A2A） = 卡上的自声明条目 {id,name,description,tags,examples}
//	Agent Skill（SKILL.md） = 目录包（SKILL.md + 脚本/资源），有内容、有版本
//
// 卡上只放前者；后者的内容走 Artifact/FileStore，版本用卡 version +
// metadata 里的内容 hash 表达。两者绝不混用：卡字段里不出现代码，
// 重装 manifest 里不出现绝对路径。
//
// 配置形状抄 CrewAI 的三字段（skills / mcps / a2a，见 crewai.go），
// 但不引入 CrewAI 运行时。
//
// 本包是纯计算/只读扫描：不改 piauth 同步逻辑，不改预同步触发，
// 不写远端文件。消费方（presync-manifest、a2a-server）拿类型与生成函数
// 自行接线。
package skills
