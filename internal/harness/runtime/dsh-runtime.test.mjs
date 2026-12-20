import assert from "node:assert/strict";
import { execFileSync, spawn } from "node:child_process";
import { chmodSync, mkdtempSync, readFileSync, rmSync, writeFileSync } from "node:fs";
import { tmpdir } from "node:os";
import { basename, join } from "node:path";
import readline from "node:readline";
import test from "node:test";
import {
  dshContextUsage,
  dshEffortVariable,
  dshProxyExecutable,
  dshUserHomeVariable,
  withDSHProxy,
} from "./dsh-runtime.mjs";

// A stand-in DSH: records every ACP line and answers each request, refusing
// the reasoning level "refused".
const fakeDSH = `#!/usr/bin/env node
import { appendFileSync } from "node:fs";
import readline from "node:readline";
const lines = readline.createInterface({ input: process.stdin });
lines.on("line", (line) => {
  appendFileSync(process.env.FAKE_DSH_LOG, line + "\\n");
  const message = JSON.parse(line);
  if (message.id === undefined) return;
  const reply = message.params?.value === "refused"
    ? { jsonrpc: "2.0", id: message.id, error: { code: -32602, message: "unknown level" } }
    : { jsonrpc: "2.0", id: message.id, result: { args: process.argv.slice(2), home: process.env.HOME } };
  process.stdout.write(JSON.stringify({ jsonrpc: "2.0", method: "session/update", params: { for: message.id } }) + "\\n");
  if (message.method === "session/prompt") {
    for (const update of [
      { sessionUpdate: "tool_call", toolCallId: "t1", title: "bash", rawInput: { command: "ls" } },
      { sessionUpdate: "tool_call", toolCallId: "t2", title: "Read README.md" },
      { sessionUpdate: "tool_call", toolCallId: "t3", title: "todo_write", name: "own" },
      { sessionUpdate: "tool_call_update", toolCallId: "t1", title: "bash", status: "completed" },
    ]) {
      process.stdout.write(JSON.stringify({ jsonrpc: "2.0", method: "session/update", params: { sessionId: "s1", update } }) + "\\n");
    }
  }
  process.stdout.write(JSON.stringify(reply) + "\\n");
});
`;

function installProxy(t) {
  const root = mkdtempSync(join(tmpdir(), "dieter-dsh-proxy-"));
  t.after(() => rmSync(root, { recursive: true, force: true }));
  const recipe = withDSHProxy({
    harnessId: "dsh",
    bootstrapDir: root,
    files: [{ path: `${root}/bridge.mjs`, content: "" }],
    commands: [{ command: "true" }],
  });
  assert.deepEqual(
    recipe.files.map((file) => basename(file.path)),
    ["bridge.mjs", `${dshProxyExecutable}.mjs`],
  );
  for (const file of recipe.files) writeFileSync(file.path, file.content);
  for (const { command } of recipe.commands) execFileSync("sh", ["-c", command], { cwd: root });
  const bin = join(root, "home", ".local", "bin");
  writeFileSync(join(bin, "dsh"), fakeDSH);
  chmodSync(join(bin, "dsh"), 0o755);
  return { executable: join(bin, dshProxyExecutable), log: join(root, "dsh.log") };
}

function startProxy(t, effort, environment = {}) {
  const { executable, log } = installProxy(t);
  writeFileSync(log, "");
  const proxy = spawn(executable, ["--acp"], {
    env: { ...process.env, FAKE_DSH_LOG: log, [dshEffortVariable]: effort, ...environment },
    stdio: ["pipe", "pipe", "pipe"],
  });
  let stderr = "";
  proxy.stderr.on("data", (chunk) => (stderr += chunk));
  const received = [];
  const waiting = new Map();
  readline.createInterface({ input: proxy.stdout }).on("line", (line) => {
    const message = JSON.parse(line);
    received.push(message);
    if (message.method === undefined) waiting.get(message.id)?.(message);
  });
  let id = 0;
  return {
    received,
    stderr: () => stderr,
    sent: () =>
      readFileSync(log, "utf8")
        .split("\n")
        .filter(Boolean)
        .map((line) => JSON.parse(line)),
    request(method, params) {
      const requestId = ++id;
      const response = new Promise((resolve) => waiting.set(requestId, resolve));
      proxy.stdin.write(JSON.stringify({ jsonrpc: "2.0", id: requestId, method, params }) + "\n");
      return response;
    },
    async close() {
      proxy.stdin.end();
      return new Promise((resolve) => proxy.once("close", resolve));
    },
  };
}

const route = (sent) =>
  sent.map((message) =>
    message.method === "session/set_config_option"
      ? `${message.params.configId}=${message.params.value}`
      : message.method,
  );

test("applies the turn's reasoning level before each model's first prompt", async (t) => {
  const proxy = startProxy(t, "max");
  const created = await proxy.request("session/new", { cwd: "/tmp" });
  assert.deepEqual(created.result.args, ["--acp"]);
  await proxy.request("session/set_config_option", {
    sessionId: "s1",
    configId: "model",
    value: '["gx10","deep"]',
  });
  await proxy.request("session/prompt", { sessionId: "s1", prompt: [] });
  await proxy.request("session/prompt", { sessionId: "s1", prompt: [] });
  await proxy.request("session/set_config_option", {
    sessionId: "s1",
    configId: "model",
    value: "x",
  });
  await proxy.request("session/prompt", { sessionId: "s1", prompt: [] });
  assert.equal(await proxy.close(), 0);

  assert.deepEqual(route(proxy.sent()), [
    "session/new",
    'model=["gx10","deep"]',
    "reasoning_effort=max",
    "session/prompt",
    "session/prompt",
    "model=x",
    "reasoning_effort=max",
    "session/prompt",
  ]);
  // The client sees DSH's notifications but only its own responses.
  const responses = proxy.received.filter((message) => message.method === undefined);
  assert.deepEqual(
    responses.map((message) => message.id),
    [1, 2, 3, 4, 5, 6],
  );
  assert.equal(proxy.received.filter((message) => message.params?.for !== undefined).length, 8);
});

test("without a reasoning level it passes every message through", async (t) => {
  const proxy = startProxy(t, "");
  await proxy.request("session/prompt", { sessionId: "s1", prompt: [] });
  assert.equal(await proxy.close(), 0);
  assert.deepEqual(route(proxy.sent()), ["session/prompt"]);
});

test("a refused reasoning level still runs the prompt", async (t) => {
  const proxy = startProxy(t, "refused");
  const prompted = await proxy.request("session/prompt", { sessionId: "s1", prompt: [] });
  assert.ok(prompted.result);
  assert.equal(await proxy.close(), 0);
  assert.deepEqual(route(proxy.sent()), ["reasoning_effort=refused", "session/prompt"]);
  assert.match(proxy.stderr(), /refused reasoning effort refused: unknown level/);
});

test("runs DSH with the user's home and names its tool calls", async (t) => {
  const proxy = startProxy(t, "", {
    HOME: "/private/bootstrap/home",
    [dshUserHomeVariable]: "/Users/someone",
  });
  const created = await proxy.request("session/new", { cwd: "/tmp" });
  assert.equal(created.result.home, "/Users/someone");
  await proxy.request("session/prompt", { sessionId: "s1", prompt: [] });
  assert.equal(await proxy.close(), 0);
  const tools = proxy.received
    .filter((message) => message.params?.update?.toolCallId)
    .map(({ params: { update } }) => [update.sessionUpdate, update.title, update.name]);
  assert.deepEqual(tools, [
    ["tool_call", "bash", "bash"],
    ["tool_call", "Read README.md", undefined],
    ["tool_call", "todo_write", "own"],
    ["tool_call_update", "bash", undefined],
  ]);
});

test("without the user's home DSH keeps the home it was started with", async (t) => {
  const proxy = startProxy(t, "", { HOME: "/private/bootstrap/home", [dshUserHomeVariable]: "" });
  const created = await proxy.request("session/new", { cwd: "/tmp" });
  assert.equal(created.result.home, "/private/bootstrap/home");
  assert.equal(await proxy.close(), 0);
});

test("reads DSH's context usage from its raw usage updates", () => {
  const usage = (rawValue) => dshContextUsage({ type: "raw", rawValue });
  assert.deepEqual(usage({ sessionUpdate: "usage_update", used: 6722, size: 1048576 }), {
    usedTokens: 6722,
    windowTokens: 1048576,
  });
  assert.deepEqual(usage({ sessionUpdate: "usage_update", used: 10 }), {
    usedTokens: 10,
    windowTokens: 0,
  });
  assert.equal(usage({ sessionUpdate: "usage_update", used: 0, size: 5 }), undefined);
  assert.equal(usage({ sessionUpdate: "tool_call" }), undefined);
  assert.equal(dshContextUsage({ type: "finish-step", usage: {} }), undefined);
});
