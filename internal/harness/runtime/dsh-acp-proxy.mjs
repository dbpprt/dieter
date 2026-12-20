#!/usr/bin/env node
// Dieter's ACP proxy for DSH. The ACP bridge starts it in place of `dsh`. It
// starts the pinned DSH installed next to it with the same arguments and
// passes every ACP message through, with three additions:
//
// - DSH runs with the user's home directory (DIETER_DSH_USER_HOME). The
//   bridge starts its agents with the bootstrap's private home, so commands
//   DSH ran saw no ~/.gitconfig, ~/.ssh or CLI logins. DSH keeps its own
//   state in DSH_HOME either way.
// - It applies the turn's reasoning effort (DIETER_DSH_REASONING_EFFORT)
//   through DSH's standard `reasoning_effort` session option before a
//   session's first prompt and again after any other option (the model)
//   changes. The ACP adapter itself only maps the model.
// - It names each tool call after its title. DSH titles a call with the
//   tool's name but sends no `name`, from which the bridge names the call;
//   without one the bridge invents a name from the call's id.
//
// It is copied into the bootstrap's private home, so it uses Node built-ins
// only.
import { spawn } from "node:child_process";
import { dirname, join } from "node:path";
import readline from "node:readline";

const effortOption = "reasoning_effort";
const effort = (process.env.DIETER_DSH_REASONING_EFFORT || "").trim();
const requestTimeoutMs = 30_000;

const userHome = (process.env.DIETER_DSH_USER_HOME || "").trim();
const toolNamePattern = /^[A-Za-z_][A-Za-z0-9_-]{0,127}$/;

const child = spawn(join(dirname(process.argv[1]), "dsh"), process.argv.slice(2), {
  env: userHome ? { ...process.env, HOME: userHome } : process.env,
  stdio: ["pipe", "pipe", "inherit"],
});
child.stdin.on("error", () => {});
child.on("error", (error) => {
  process.stderr.write(`dieter-dsh-acp: cannot start DSH: ${error.message}\n`);
  process.exit(127);
});
for (const signal of ["SIGTERM", "SIGINT", "SIGHUP"]) {
  process.on(signal, () => child.kill(signal));
}

// Requests this proxy sent to DSH, by id; their responses stay here.
const own = new Map();
let sequence = 0;
// Sessions whose effort is applied for the current model.
const applied = new Set();

function toAgent(line) {
  child.stdin.write(`${line}\n`);
}

function applyEffort(sessionId) {
  const id = `dieter-dsh-acp-${++sequence}`;
  return new Promise((resolve) => {
    const timer = setTimeout(() => {
      own.delete(id);
      process.stderr.write(`dieter-dsh-acp: DSH did not confirm reasoning effort ${effort}\n`);
      resolve();
    }, requestTimeoutMs);
    own.set(id, (response) => {
      clearTimeout(timer);
      if (response.error) {
        const message = response.error.message || JSON.stringify(response.error);
        process.stderr.write(
          `dieter-dsh-acp: DSH refused reasoning effort ${effort}: ${message}\n`,
        );
      }
      resolve();
    });
    toAgent(
      JSON.stringify({
        jsonrpc: "2.0",
        id,
        method: "session/set_config_option",
        params: { sessionId, configId: effortOption, value: effort },
      }),
    );
  });
}

async function fromClient(line) {
  if (effort) {
    let message;
    try {
      message = JSON.parse(line);
    } catch {
      message = undefined;
    }
    const params = message && typeof message === "object" ? message.params : undefined;
    const sessionId = params && typeof params.sessionId === "string" ? params.sessionId : "";
    if (sessionId && message.method === "session/set_config_option") {
      if (params.configId !== effortOption) applied.delete(sessionId);
    } else if (sessionId && message.method === "session/prompt" && !applied.has(sessionId)) {
      applied.add(sessionId);
      await applyEffort(sessionId);
    }
  }
  toAgent(line);
}

// Client lines are handled in order; a prompt waits for its effort.
let clientQueue = Promise.resolve();
const clientLines = readline.createInterface({ input: process.stdin, crlfDelay: Infinity });
clientLines.on("line", (line) => {
  clientQueue = clientQueue.then(() => fromClient(line));
});
clientLines.on("close", () => {
  clientQueue = clientQueue.then(() => child.stdin.end());
});

function namedToolCall(line) {
  if (!line.includes('"sessionUpdate":"tool_call"')) return line;
  let message;
  try {
    message = JSON.parse(line);
  } catch {
    return line;
  }
  const update = message?.method === "session/update" ? message.params?.update : undefined;
  if (
    update?.sessionUpdate !== "tool_call" ||
    update.name != null ||
    typeof update.title !== "string" ||
    !toolNamePattern.test(update.title)
  )
    return line;
  update.name = update.title;
  return JSON.stringify(message);
}

const agentLines = readline.createInterface({ input: child.stdout, crlfDelay: Infinity });
agentLines.on("line", (line) => {
  if (own.size > 0) {
    try {
      const message = JSON.parse(line);
      const settle = message && typeof message.id === "string" && own.get(message.id);
      if (settle && !Object.hasOwn(message, "method")) {
        own.delete(message.id);
        settle(message);
        return;
      }
    } catch {
      // Not JSON: pass it through like every other line.
    }
  }
  process.stdout.write(`${namedToolCall(line)}\n`);
});

child.on("close", (code, signal) => {
  for (const settle of own.values()) settle({ error: { message: "DSH exited" } });
  own.clear();
  process.exitCode = code ?? (signal ? 1 : 0);
  process.stdin.destroy();
});
