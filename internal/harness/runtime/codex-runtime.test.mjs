import assert from "node:assert/strict";
import test from "node:test";
import { createServer } from "node:http";
import { spawn } from "node:child_process";
import {
  mkdtemp,
  mkdir,
  readFile,
  readdir,
  realpath,
  rm,
  symlink,
  writeFile,
} from "node:fs/promises";
import { tmpdir } from "node:os";
import { dirname, join } from "node:path";
import { fileURLToPath } from "node:url";
import { createCodex } from "@ai-sdk/harness-codex";
import { createSubagentCapabilityCollector, observeHarnessCapabilities } from "./capabilities.mjs";
import { createLocalCodex } from "./codex-runtime.mjs";
import { runtimePackageVersion } from "./runtime-packages.mjs";

const runtimeRoot = dirname(fileURLToPath(import.meta.url));

test("Codex bootstrap links the runtime's locked CLI without a package manager or bridge changes", async () => {
  const original = await createCodex().getBootstrap();
  const recipe = await createLocalCodex({
    model: "gpt-6-astra",
    reasoningEffort: "ultra",
  }).getBootstrap();
  const manifest = JSON.parse(
    recipe.files.find((file) => file.path === `${recipe.bootstrapDir}/package.json`).content,
  );
  const lock = JSON.parse(await readFile(join(runtimeRoot, "package-lock.json"), "utf8"));
  assert.equal(
    manifest.dependencies["@openai/codex"],
    lock.packages["node_modules/@openai/codex"].version,
  );
  assert.equal(manifest.dependencies.ws, lock.packages["node_modules/ws"].version);
  assert.deepEqual(recipe.commands, [{ command: "node dieter-runtime-link.mjs" }]);
  assert(!recipe.files.some((file) => file.path.endsWith("pnpm-lock.yaml")));
  assert.equal(
    recipe.files.find((file) => file.path.endsWith("/bridge.mjs")).content,
    original.files.find((file) => file.path.endsWith("/bridge.mjs")).content,
  );
  const collector = createSubagentCapabilityCollector({
    provider: "codex",
    messageId: "smoke",
    emit: () => {},
  });
  const observed = await observeHarnessCapabilities(createLocalCodex(), collector).getBootstrap();
  const bridge = observed.files.find((file) => file.path.endsWith("/bridge.mjs")).content;
  assert.match(bridge, /notification\.method === "turn\/plan\/updated"/);
  assert.match(bridge, /send\(\{ type: "raw", rawValue: event \}\)/);
});

test("Codex bootstrap replaces links into a removed runtime before it is marked", async (t) => {
  const recipe = await createLocalCodex().getBootstrap();
  const base = await realpath(await mkdtemp(join(tmpdir(), "dieter-codex-bootstrap-")));
  t.after(() => rm(base, { recursive: true, force: true }));
  for (const file of recipe.files) {
    const path = join(base, file.path.slice(recipe.bootstrapDir.length + 1));
    await mkdir(dirname(path), { recursive: true });
    await writeFile(path, file.content);
  }
  // What an interrupted relink of an older bootstrap left behind.
  await mkdir(join(base, "node_modules", "@openai"), { recursive: true });
  await symlink(
    join(base, "removed-runtime", "codex"),
    join(base, "node_modules", "@openai", "codex"),
  );
  await symlink(join(base, "removed-runtime", "ws"), join(base, "node_modules", "ws"));
  const run = () =>
    new Promise((resolve, reject) => {
      const child = spawn("/bin/sh", ["-c", recipe.commands[0].command], {
        cwd: base,
        stdio: ["ignore", "ignore", "pipe"],
      });
      let stderr = "";
      child.stderr.on("data", (chunk) => {
        stderr += chunk;
      });
      child.once("error", reject);
      child.once("exit", (code) => resolve({ code, stderr }));
    });
  const linked = await run();
  assert.equal(linked.code, 0, linked.stderr);
  assert.equal(
    await realpath(join(base, "node_modules", "@openai", "codex")),
    await realpath(join(runtimeRoot, "node_modules", "@openai", "codex")),
  );
  assert.equal(
    await realpath(join(base, "node_modules", "ws")),
    await realpath(join(runtimeRoot, "node_modules", "ws")),
  );
});

for (const recoverMissingRollout of [false, true]) {
  test(
    recoverMissingRollout
      ? "bundled Codex replaces a missing rollout, persists the new thread, and resumes its history"
      : "bundled Codex resumes a GPT-6.1 Sol Ultra session with GPT-6.3 Astra Persistent",
    { timeout: 90000 },
    async (t) => {
      const root = await realpath(await mkdtemp(join(tmpdir(), "dieter-codex-runtime-")));
      const projectPath = join(root, "project");
      const codexHome = join(root, "codex");
      await Promise.all([mkdir(projectPath), mkdir(codexHome)]);
      t.after(() => rm(root, { recursive: true, force: true }));
      const requests = [];
      const server = createServer(async (request, response) => {
        let body = "";
        for await (const chunk of request) body += chunk;
        if (request.url !== "/v1/responses") {
          response.writeHead(404).end("{}");
          return;
        }
        requests.push(JSON.parse(body));
        response.writeHead(200, { "content-type": "text/event-stream" });
        for (const event of responseEvents(requests.length)) {
          response.write(`event: ${event.type}\ndata: ${JSON.stringify(event)}\n\n`);
        }
        response.end();
      });
      await new Promise((resolve) => server.listen(0, "127.0.0.1", resolve));
      t.after(() => {
        server.closeAllConnections();
        server.close();
      });
      // Only disposable credentials and temporary provider state reach this child.
      // Bootstrap links the runtime's packages; inference reaches only the fixture.
      const environment = {
        PATH: process.env.PATH,
        HOME: root,
        TMPDIR: root,
        CODEX_HOME: codexHome,
        OPENAI_BASE_URL: `http://127.0.0.1:${server.address().port}/v1`,
        CODEX_API_KEY: "dieter-loopback-fixture",
      };
      const base = {
        harness: "codex",
        adapter: "codex",
        sessionId: "sol-session",
        projectPath,
        runtimeRoot: join(root, "runtime"),
        model: "gpt-6.1-sol",
        effort: "ultra",
        options: { fast_mode: "true" },
        prompt: "First isolated fixture turn.",
        responseMessageId: "first",
      };
      const missingThreadId = "01a1de54-418b-7252-b916-90cc486527ec";
      const first = await runWorker(
        {
          ...base,
          ...(recoverMissingRollout
            ? {
                session: {
                  type: "resume-session",
                  harnessId: "codex",
                  specificationVersion: "harness-v1",
                  data: { threadId: missingThreadId },
                },
              }
            : {}),
        },
        environment,
      );
      assert.equal(first.code, 0, first.stderr);
      assert(
        !first.frames.some(
          (frame) =>
            frame.type === "error" || (frame.type === "chunk" && frame.chunk.type === "error"),
        ),
        first.stderr,
      );
      assert(
        first.frames.some(
          (frame) =>
            frame.type === "chunk" &&
            frame.chunk.type === "text-delta" &&
            frame.chunk.delta === "Fixture response 1.",
        ),
      );
      assert(!first.frames.some((frame) => frame.type === "error"), JSON.stringify(first.frames));
      const state = first.frames.find((frame) => frame.type === "session").state;
      assert.equal(typeof state.data.threadId, "string");
      assert.notEqual(state.data.threadId, missingThreadId);
      assert.equal(first.frames.filter((frame) => frame.chunk?.type === "start").length, 1);
      const notices = first.frames.filter(
        (frame) =>
          frame.chunk?.type === "text-delta" &&
          frame.chunk.delta.includes("without the earlier conversation context"),
      );
      assert.equal(notices.length, recoverMissingRollout ? 1 : 0);
      assert.doesNotMatch(first.stderr, /sandbox.*deprecated/);
      const resumedModel = recoverMissingRollout ? "gpt-6-astra" : "gpt-6.3-astra";
      const resumedEffort = recoverMissingRollout ? "medium" : "persistent";
      const second = await runWorker(
        {
          ...base,
          session: state,
          model: resumedModel,
          effort: resumedEffort,
          options: { fast_mode: "false" },
          prompt: "Second isolated fixture turn.",
          responseMessageId: "second",
        },
        environment,
      );
      assert.equal(second.code, 0, second.stderr);
      assert.equal(
        second.frames.find((frame) => frame.type === "session").state.data.threadId,
        state.data.threadId,
      );
      assert(
        second.frames.some(
          (frame) =>
            frame.type === "chunk" &&
            frame.chunk.type === "text-delta" &&
            frame.chunk.delta === "Fixture response 2.",
        ),
      );
      assert.equal(requests.length, 2);
      if (recoverMissingRollout) {
        assert.match(JSON.stringify(requests[0].input), /ask the user.*instead of guessing/);
        assert(
          !second.frames.some((frame) =>
            frame.chunk?.delta?.includes("without the earlier conversation context"),
          ),
        );
      }
      assert.equal(requests[0].model, "gpt-6.1-sol");
      assert.equal(requests[0].service_tier, "priority");
      assert.equal(requests[1].model, resumedModel);
      if (recoverMissingRollout) assert.equal(requests[1].reasoning.effort, resumedEffort);
      assert.notEqual(requests[1].service_tier, "priority");
      assert.match(JSON.stringify(requests[1].input), /First isolated fixture turn/);
      assert.match(JSON.stringify(requests[1].input), /Fixture response 1/);
      assert.doesNotMatch(
        first.stderr + second.stderr,
        /model metadata.*not found|requires a newer version/i,
      );

      const records = [];
      for (const file of await readdir(join(codexHome, "sessions"), { recursive: true })) {
        if (!file.endsWith(".jsonl")) continue;
        const text = await readFile(join(codexHome, "sessions", file), "utf8");
        records.push(
          ...text
            .trim()
            .split("\n")
            .map((line) => JSON.parse(line)),
        );
      }
      assert(
        records.some(
          (record) =>
            record.type === "session_meta" &&
            record.payload.cli_version === runtimePackageVersion("@openai/codex"),
        ),
      );
      const turns = records
        .filter((record) => record.type === "turn_context")
        .map((record) => record.payload);
      // Codex records the selected mode even when its wire effort differs.
      assert(turns.some((turn) => turn.model === "gpt-6.1-sol" && turn.effort === "ultra"));
      assert(turns.some((turn) => turn.model === resumedModel && turn.effort === resumedEffort));
    },
  );
}

async function runProviderTurn(t, respond, { id, prompt, config, model = "gpt-6-astra" }) {
  const root = await realpath(await mkdtemp(join(tmpdir(), "dieter-codex-provider-")));
  const projectPath = join(root, "project");
  const codexHome = join(root, "codex");
  await Promise.all([mkdir(projectPath), mkdir(codexHome)]);
  t.after(() => rm(root, { recursive: true, force: true }));
  if (config) await writeFile(join(codexHome, "config.toml"), config);
  let requests = 0;
  let fixtureError;
  const server = createServer(async (request, response) => {
    let body = "";
    for await (const chunk of request) body += chunk;
    if (request.url !== "/v1/responses") {
      response.writeHead(404).end("{}");
      return;
    }
    requests += 1;
    try {
      respond(requests, response, JSON.parse(body));
    } catch (error) {
      fixtureError ??= error;
      response.writeHead(500).end();
    }
  });
  await new Promise((resolve) => server.listen(0, "127.0.0.1", resolve));
  t.after(() => {
    server.closeAllConnections();
    server.close();
  });
  const result = await runWorker(
    {
      harness: "codex",
      adapter: "codex",
      sessionId: `${id}-session`,
      projectPath,
      runtimeRoot: join(root, "runtime"),
      model,
      prompt,
      responseMessageId: id,
    },
    {
      PATH: process.env.PATH,
      HOME: root,
      TMPDIR: root,
      CODEX_HOME: codexHome,
      OPENAI_BASE_URL: `http://127.0.0.1:${server.address().port}/v1`,
      CODEX_API_KEY: "dieter-loopback-fixture",
    },
  );
  if (fixtureError) throw fixtureError;
  return { ...result, requests };
}

// Codex reports provider stream retries as top-level `error` events and keeps
// running. These turns must not fail on the notice itself.
async function runFlakyProviderTurn(t, respond) {
  const result = await runProviderTurn(t, respond, { id: "retry", prompt: "Retry fixture turn." });
  const chunks = result.frames
    .filter((frame) => frame.type === "chunk")
    .map((frame) => frame.chunk);
  const statuses = result.frames
    .filter((frame) => frame.type === "capability" && frame.capability.id === "provider-status")
    .map((frame) => frame.capability);
  return { ...result, chunks, statuses };
}

function dropStreamAfterStart(response, index) {
  const [created] = responseEvents(index);
  response.writeHead(200, { "content-type": "text/event-stream" });
  response.write(`event: ${created.type}\ndata: ${JSON.stringify(created)}\n\n`);
  setTimeout(() => response.socket.destroy(), 20);
}

function completeStream(response, index, item) {
  response.writeHead(200, { "content-type": "text/event-stream" });
  for (const event of responseEvents(index, item))
    response.write(`event: ${event.type}\ndata: ${JSON.stringify(event)}\n\n`);
  response.end();
}

test(
  "bundled Codex streams subagent lifecycle from the app server",
  { timeout: 90000 },
  async (t) => {
    const parentPrompt = "Delegate the fixture task, then wait for the result.";
    const childPrompt = "Report the isolated fixture finding.";
    let childResponse;
    let waiting = false;
    function releaseChild() {
      if (waiting && childResponse) completeStream(...childResponse);
    }
    const result = await runProviderTurn(
      t,
      (index, response, body) => {
        const spawnCall = "spawn-fixture";
        const waitCall = "wait-fixture";
        const spawned = body.input.find(
          (item) => item.type === "function_call_output" && item.call_id === spawnCall,
        );
        const waited = body.input.some(
          (item) => item.type === "function_call_output" && item.call_id === waitCall,
        );
        if (waited) {
          completeStream(response, index);
        } else if (spawned) {
          assert.match(spawned.output, /"agent_id"/);
          const { agent_id: agentId } = JSON.parse(spawned.output);
          completeStream(
            response,
            index,
            agentToolCall(waitCall, "wait_agent", { targets: [agentId] }),
          );
          waiting = true;
          releaseChild();
        } else if (JSON.stringify(body.input).includes(parentPrompt)) {
          const tools = (body.tools ?? []).map(({ name, tools }) => [
            name,
            tools?.map((tool) => tool.name),
          ]);
          assert(
            tools.some(
              ([name, members]) => name === "multi_agent_v1" && members?.includes("spawn_agent"),
            ),
            JSON.stringify(tools),
          );
          completeStream(
            response,
            index,
            agentToolCall(spawnCall, "spawn_agent", { message: childPrompt }),
          );
        } else {
          childResponse = [response, index];
          releaseChild();
        }
      },
      {
        id: "delegation",
        prompt: parentPrompt,
        model: "gpt-5.4",
        config: "[features]\nmulti_agent = true\nmulti_agent_v2 = false\n",
      },
    );
    assert.equal(result.code, 0, result.stderr);
    assert(!result.frames.some((frame) => frame.type === "error"), JSON.stringify(result.frames));
    const agents = result.frames
      .filter((frame) => frame.type === "capability" && frame.capability.id === "subagents")
      .map((frame) => frame.capability.subagent);
    assert.equal(agents.length, 2, JSON.stringify(result.frames));
    const [started, completed] = agents;
    assert(["pending", "running"].includes(started.status), JSON.stringify(started));
    assert.equal(started.task, childPrompt);
    assert.equal(started.messageId, "delegation");
    assert.equal(started.provider, "codex");
    assert.equal(completed.id, started.id);
    assert.equal(completed.status, "completed");
    assert.match(completed.recentOutput.join("\n"), /Fixture response/);
  },
);

function agentToolCall(callId, name, args) {
  return {
    id: `item_${callId}`,
    type: "function_call",
    call_id: callId,
    name,
    namespace: "multi_agent_v1",
    arguments: JSON.stringify(args),
    status: "completed",
  };
}

test(
  "bundled Codex completes a turn after a transient provider stream drop",
  { timeout: 90000 },
  async (t) => {
    const turn = await runFlakyProviderTurn(t, (index, response) =>
      index === 1 ? dropStreamAfterStart(response, index) : completeStream(response, index),
    );
    assert.equal(turn.code, 0, turn.stderr);
    assert.equal(turn.requests, 2);
    assert(!turn.chunks.some((chunk) => chunk.type === "error"), JSON.stringify(turn.chunks));
    assert(!turn.frames.some((frame) => frame.type === "error"), JSON.stringify(turn.frames));
    assert(
      turn.chunks.some(
        (chunk) => chunk.type === "text-delta" && chunk.delta === "Fixture response 2.",
      ),
    );
    assert.equal(turn.chunks.at(-1).type, "finish");
    assert.deepEqual(
      turn.statuses.map((status) => [
        status.operation,
        status.status?.state,
        status.status?.attempt,
        status.status?.maxAttempts,
      ]),
      [
        ["replace", "reconnecting", 1, 5],
        ["clear", undefined, undefined, undefined],
      ],
    );
    assert.equal(turn.statuses[0].status.messageId, "retry");
    assert.match(turn.statuses[0].status.message, /^Reconnecting\.\.\. 1\/5/);
    // The notice remains diagnosable in the worker log.
    assert.match(turn.stderr, /\[harness:codex:warn\] Reconnecting\.\.\. 1\/5/);
  },
);

test(
  "bundled Codex fails with its final provider error after exhausting stream retries",
  { timeout: 120000 },
  async (t) => {
    const turn = await runFlakyProviderTurn(t, (index, response) =>
      dropStreamAfterStart(response, index),
    );
    const errors = turn.chunks.filter((chunk) => chunk.type === "error");
    assert.equal(errors.length, 1, JSON.stringify(turn.chunks));
    assert.match(errors[0].errorText, /stream disconnected before completion/);
    assert.doesNotMatch(errors[0].errorText, /^Reconnecting\.\.\./);
    assert.equal(turn.requests, 6);
    assert.deepEqual(
      turn.statuses.map((status) => status.status?.attempt ?? status.operation),
      [1, 2, 3, 4, 5, "clear"],
    );
  },
);

test(
  "bundled Codex fails promptly on a permanent provider error",
  { timeout: 90000 },
  async (t) => {
    const turn = await runFlakyProviderTurn(t, (_index, response) => {
      response.writeHead(400, { "content-type": "application/json" });
      response.end(
        JSON.stringify({
          error: {
            message: "Fixture rejects this request.",
            type: "invalid_request_error",
            code: "fixture_rejected",
          },
        }),
      );
    });
    const errors = turn.chunks.filter((chunk) => chunk.type === "error");
    assert.equal(errors.length, 1, JSON.stringify(turn.chunks));
    assert.match(errors[0].errorText, /Fixture rejects this request/);
    assert.equal(turn.requests, 1);
    assert.deepEqual(turn.statuses, []);
  },
);

async function runWorker(request, env) {
  const child = spawn(process.execPath, [join(runtimeRoot, "runner.mjs")], {
    env,
    stdio: ["pipe", "pipe", "pipe"],
    timeout: 40000,
    killSignal: "SIGTERM",
  });
  let stdout = "",
    stderr = "";
  child.stdout.on("data", (data) => {
    stdout += data;
  });
  child.stderr.on("data", (data) => {
    stderr += data;
  });
  child.stdin.end(`${JSON.stringify(request)}\n`);
  const code = await new Promise((resolve, reject) => {
    child.once("error", reject);
    child.once("close", resolve);
  });
  const frames = stdout
    .split("\n")
    .filter(Boolean)
    .map((line) => JSON.parse(line));
  return { code, stderr, frames };
}

function responseEvents(
  index,
  item = {
    id: `message_${index}`,
    type: "message",
    role: "assistant",
    phase: "final_answer",
    status: "completed",
    content: [{ type: "output_text", text: `Fixture response ${index}.`, annotations: [] }],
  },
) {
  return [
    {
      type: "response.created",
      response: { id: `response_${index}`, status: "in_progress", output: [] },
    },
    {
      type: "response.output_item.added",
      output_index: 0,
      item: item.type === "message" ? { ...item, status: "in_progress", content: [] } : item,
    },
    ...(item.type === "message"
      ? [
          {
            type: "response.output_text.delta",
            item_id: item.id,
            output_index: 0,
            content_index: 0,
            delta: item.content[0].text,
          },
        ]
      : []),
    { type: "response.output_item.done", output_index: 0, item },
    {
      type: "response.completed",
      response: {
        id: `response_${index}`,
        status: "completed",
        output: [item],
        usage: {
          input_tokens: 10,
          output_tokens: 5,
          total_tokens: 15,
          input_tokens_details: { cached_tokens: 0 },
          output_tokens_details: { reasoning_tokens: 0 },
        },
      },
    },
  ];
}
