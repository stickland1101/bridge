#!/usr/bin/env node
// Minimal stand-in for `pi --mode rpc`, used by tests/test_piacp_retry_settled.py.
//
// The bundle spawns `PI_ACP_PI_COMMAND --mode rpc --no-themes --approve` and talks
// pure NDJSON: `{type, id, ...}` commands in, `{type:"response", id, ...}` replies
// plus `{type:"<pi event>"}` notifications out. This script answers the handful of
// commands pi-acp uses and replays a scripted pi event stream (the shapes come from
// real pi 1.5.2 / 1.8.0 captures, see reports/piacp-retry-settled-20261205.md).
//
// Scenario file (PIACP_MOCK_SCENARIO): {"prompts":[{"events":[{"at":ms,"event":{...}}]}]}
// `at` is the delay in ms after the prompt command (monotonic, not additive).
import { readFileSync } from "node:fs";
import readline from "node:readline";

const scenarioPath = process.env.PIACP_MOCK_SCENARIO;
if (!scenarioPath) {
  process.stderr.write("PIACP_MOCK_SCENARIO is not set\n");
  process.exit(2);
}
const scenario = JSON.parse(readFileSync(scenarioPath, "utf8"));
const prompts = Array.isArray(scenario.prompts) ? scenario.prompts : [scenario];

const write = (obj) => process.stdout.write(JSON.stringify(obj) + "\n");
const timers = [];
let promptCount = 0;

const rl = readline.createInterface({ input: process.stdin });
rl.on("line", (line) => {
  if (!line.trim()) return;
  let cmd;
  try {
    cmd = JSON.parse(line);
  } catch {
    return;
  }
  const id = cmd.id;
  const reply = (data) => {
    const base = { id, type: "response", command: cmd.type, success: true };
    write(data === undefined ? base : { ...base, data });
  };
  switch (cmd.type) {
    case "get_state":
      // pi-acp derives the session model/thinking config from get_state, so the mock
      // has to look like an authenticated pi with one provider and thinking levels.
      reply({
        sessionId: "mock-session",
        sessionFile: null,
        isStreaming: false,
        messageCount: 0,
        thinkingLevel: "off",
        model: { provider: "stub", id: "stub-model", name: "Stub Model" }
      });
      return;
    case "get_available_models":
      reply({ models: [{ provider: "stub", id: "stub-model", name: "Stub Model" }] });
      return;
    case "get_available_thinking_levels":
      reply({ levels: ["off", "low", "medium", "high"] });
      return;
    case "get_session_stats":
      // No contextUsage -> pi-acp emits no usage_update (see toUsageUpdate).
      reply({});
      return;
    case "prompt": {
      const run = prompts[Math.min(promptCount, prompts.length - 1)];
      promptCount += 1;
      reply({ disposition: "started" });
      for (const step of run.events) {
        timers.push(setTimeout(() => write(step.event), Number(step.at) || 0));
      }
      return;
    }
    case "abort":
      reply();
      return;
    default:
      reply({});
      return;
  }
});

const bye = () => {
  for (const t of timers) clearTimeout(t);
  process.exit(0);
};
process.stdin.on("end", bye);
process.stdin.on("close", bye);
process.on("SIGTERM", bye);
process.on("SIGINT", bye);
