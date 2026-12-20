import assert from "node:assert/strict";
import { appendFile, mkdtemp, rm, writeFile } from "node:fs/promises";
import { tmpdir } from "node:os";
import { join } from "node:path";
import test from "node:test";
import { createCodex } from "@ai-sdk/harness-codex";
import {
  createNDJSONTailer,
  createSubagentCapabilityCollector,
  observeHarnessCapabilities,
  parseProviderRetryNotice,
} from "./capabilities.mjs";

test("normalizes Claude Agent tool lifecycle", () => {
  const events = [];
  const collector = createSubagentCapabilityCollector({
    provider: "claude-code",
    messageId: "m1",
    emit: (event) => events.push(event),
    now: () => "2026-08-15T10:00:00Z",
  });
  collector.consumeUIChunk({
    type: "tool-input-available",
    toolCallId: "agent-1",
    toolName: "Agent",
    input: { description: "Inspect tests", prompt: "Find the failure", subagent_type: "Explore" },
  });
  // AI SDK output chunks omit toolName; retain it from the input event.
  collector.consumeUIChunk({
    type: "tool-output-available",
    toolCallId: "agent-1",
    output: "Found it",
  });
  assert.equal(events.length, 2);
  assert.deepEqual(events[0].subagent, {
    id: "agent-1",
    provider: "claude-code",
    messageId: "m1",
    status: "running",
    startedAt: "2026-08-15T10:00:00Z",
    parentToolCallId: "agent-1",
    name: "Inspect tests",
    agentType: "Explore",
    description: "Inspect tests",
    task: "Find the failure",
    updatedAt: "2026-08-15T10:00:00Z",
  });
  assert.equal(events[1].subagent.status, "completed");
  assert.deepEqual(events[1].subagent.recentOutput, ["Found it"]);
});

test("normalizes rich OMP progress without exposing its session file", () => {
  const events = [];
  const collector = createSubagentCapabilityCollector({
    provider: "omp",
    messageId: "m2",
    emit: (event) => events.push(event),
    now: () => "2026-08-15T10:00:00Z",
  });
  collector.consumeOMPEnvelope({
    kind: "lifecycle",
    payload: {
      id: "worker-1",
      status: "started",
      agent: "scout",
      agentSource: "bundled",
      parentToolCallId: "task-1",
      sessionFile: "/private/child.jsonl",
      index: 0,
    },
  });
  collector.consumeOMPEnvelope({
    kind: "progress",
    payload: {
      agent: "scout",
      agentSource: "bundled",
      task: "Inspect the repo",
      parentToolCallId: "task-1",
      sessionFile: "/private/child.jsonl",
      progress: {
        id: "worker-1",
        status: "running",
        description: "Repository scout",
        resolvedModel: "anthropic/sonnet",
        lastIntent: "Reading tests",
        currentTool: "read",
        toolCount: 3,
        requests: 2,
        tokens: 1200,
        contextTokens: 800,
        contextWindow: 200000,
        cost: 0.03,
        durationMs: 5000,
        recentOutput: ["a", "b"],
      },
    },
  });
  const subagent = events.at(-1).subagent;
  assert.equal(subagent.status, "running");
  assert.equal(subagent.model, "anthropic/sonnet");
  assert.equal(subagent.transcriptAvailable, true);
  assert.equal("sessionFile" in subagent, false);
});

test("samples OMP heartbeats at most once per minute", () => {
  const events = [];
  const collector = createSubagentCapabilityCollector({
    provider: "omp",
    adapter: "omp-acp",
    messageId: "m-heartbeat",
    emit: (event) => events.push(event),
    now: () => "2026-08-30T10:00:00Z",
  });
  collector.consumeOMPEnvelope({
    kind: "lifecycle",
    payload: { id: "worker", status: "started", agent: "scout" },
  });
  for (let index = 1; index <= 10_000; index += 1) {
    collector.consumeOMPEnvelope({
      kind: "progress",
      payload: {
        id: "worker",
        agent: "scout",
        task: "Inspect",
        progress: {
          id: "worker",
          status: "running",
          description: "Repository scout",
          toolCount: 1,
          requests: 1,
          tokens: 500,
          contextTokens: 400,
          contextWindow: 1000,
          durationMs: index * 150,
          recentOutput: [`tick ${index}`],
        },
      },
    });
  }
  collector.consumeOMPEnvelope({
    kind: "lifecycle",
    payload: { id: "worker", status: "completed", agent: "scout" },
  });
  assert.equal(events.length, 28);
  assert.equal(events[1].subagent.durationMs, 150);
  assert.equal(events.at(-1).subagent.status, "completed");
  assert.equal(events.at(-1).subagent.durationMs, 1_500_000);
});

test("projects Claude TodoWrite as a versioned task plan", () => {
  const events = [];
  const collector = createSubagentCapabilityCollector({
    provider: "claude-code",
    messageId: "m3",
    emit: (event) => events.push(event),
    now: () => "2026-08-15T10:00:00Z",
  });
  collector.consumeUIChunk({
    type: "tool-input-available",
    toolCallId: "todo-1",
    toolName: "TodoWrite",
    input: {
      todos: [
        { content: "Inspect", activeForm: "Inspecting", status: "completed" },
        { content: "Implement", activeForm: "Implementing", status: "in_progress" },
      ],
    },
  });
  collector.consumeUIChunk({
    type: "tool-input-available",
    toolCallId: "todo-2",
    toolName: "TodoWrite",
    input: {
      todos: [
        { content: "Inspect", activeForm: "Inspecting", status: "completed" },
        { content: "Implement", activeForm: "Implementing", status: "completed" },
      ],
    },
  });
  collector.finishTaskPlan("completed");
  assert.equal(events.length, 3);
  assert.equal(events[0].id, "task-plan");
  assert.equal(events[0].plan.phases[0].tasks[1].status, "in_progress");
  assert.equal(events[1].plan.revision, 2);
  assert.equal(events[2].plan.state, "completed");
});

test("projects DSH todo_write as a versioned task plan", () => {
  const events = [];
  const collector = createSubagentCapabilityCollector({
    provider: "dsh",
    adapter: "dsh-acp",
    messageId: "m-dsh",
    emit: (event) => events.push(event),
    now: () => "2026-09-05T10:00:00Z",
  });
  collector.consumeUIChunk({
    type: "tool-input-available",
    toolCallId: "todo-dsh",
    toolName: "todo_write",
    input: {
      todos: [
        { content: "Research DSH", status: "completed" },
        { content: "Run integration test", status: "in_progress" },
      ],
    },
  });
  assert.equal(events.length, 1);
  assert.equal(events[0].plan.provider, "dsh");
  assert.equal(events[0].plan.source, "todo_write");
  assert.equal(events[0].plan.phases[0].tasks[1].status, "in_progress");
});

test("projects DSH todo_write from the ACP tool candidate before UI name normalization", () => {
  const events = [];
  const collector = createSubagentCapabilityCollector({
    provider: "dsh",
    adapter: "dsh-acp",
    messageId: "m-dsh-acp",
    emit: (event) => events.push(event),
    now: () => "2026-09-05T10:00:00Z",
  });
  collector.consumeACPToolCall({
    toolCallId: "call-1",
    title: "todo_write",
    rawInput: { todos: [{ content: "Exercise real ACP", status: "in_progress" }] },
  });
  assert.equal(events.length, 1);
  assert.equal(events[0].plan.phases[0].tasks[0].content, "Exercise real ACP");
  assert.equal(events[0].plan.source, "todo_write");
});

test("follows DSH subagents through the parent's ACP tool calls", () => {
  const events = [];
  const collector = createSubagentCapabilityCollector({
    provider: "dsh",
    adapter: "dsh-acp",
    messageId: "m-dsh-agents",
    emit: (event) => events.push(event),
    now: () => "2026-12-20T18:00:00Z",
  });
  const call = (toolCallId, name, rawInput) =>
    collector.consumeACPToolCall({ toolCallId, name, title: name, rawInput });
  // The bridge reports a result as ACP content blocks.
  const result = (toolCallId, text) =>
    collector.consumeUIChunk({
      type: "tool-output-available",
      toolCallId,
      toolName: "ignored",
      output: [{ type: "content", content: { type: "text", text } }],
    });
  const latest = (id) => events.filter((event) => event.subagent?.id === id).at(-1)?.subagent;

  call("spawn-1", "subagent", { description: "Compute 6 times 7", prompt: "compute 6*7" });
  assert.deepEqual(
    (({ name, agentType, task, status, parentToolCallId }) => ({
      name,
      agentType,
      task,
      status,
      parentToolCallId,
    }))(latest("spawn-1")),
    {
      name: "Compute 6 times 7",
      agentType: "Subagent",
      task: "compute 6*7",
      status: "running",
      parentToolCallId: "spawn-1",
    },
  );
  result("spawn-1", "started subagent agent-1");
  call("spawn-2", "subagent_fork", { description: "Review", name: "reviewer", prompt: "review" });
  result("spawn-2", "started subagent reviewer");

  call("list-1", "list_agents", {});
  result(
    "list-1",
    "Subagent capacity: running=1, limit=8\nlead [running] — root agent\nagent-1 [inactive] — Compute 6 times 7\nreviewer [running] — Review",
  );
  assert.equal(latest("spawn-1").status, "completed");
  assert.equal(latest("spawn-2").status, "running");
  assert.equal(latest("spawn-2").agentType, "Fork");

  // A follow-up starts a finished agent again; an interrupt stops one.
  call("message-1", "send_message", { agent: "agent-1", message: "and 7*8?" });
  assert.equal(latest("spawn-1").status, "running");
  assert.equal(latest("spawn-1").endedAt, undefined);
  call("interrupt-1", "interrupt_agent", { agent: "reviewer" });
  result("interrupt-1", "interrupted reviewer");
  assert.equal(latest("spawn-2").status, "aborted");

  // An agent from an earlier turn is shown through the follow-up.
  call("message-2", "send_message", { agent: "agent-0", message: "continue" });
  assert.equal(latest("message-2").description, "Follow-up to agent-0");
  assert.equal(latest("message-2").task, "continue");

  // A failed delegation is a failed subagent; other tools are not agents.
  call("spawn-3", "subagent", { description: "Broken" });
  collector.consumeUIChunk({
    type: "tool-output-error",
    toolCallId: "spawn-3",
    errorText: "capacity exceeded",
  });
  assert.equal(latest("spawn-3").status, "failed");
  assert.equal(latest("spawn-3").error, "capacity exceeded");
  call("bash-1", "bash", { command: "ls" });
  assert.equal(latest("bash-1"), undefined);

  // The prompt settles after its subagents finish.
  collector.finalize("completed");
  assert.equal(latest("spawn-1").status, "completed");
  assert.equal(latest("message-2").status, "completed");
  assert.equal(latest("spawn-2").status, "aborted");
});

test("aggregates current Claude TaskCreate and TaskUpdate lifecycle", () => {
  const events = [];
  const collector = createSubagentCapabilityCollector({
    provider: "claude-code",
    messageId: "m3-tasks",
    emit: (event) => events.push(event),
    now: () => "2026-08-15T10:00:00Z",
  });
  collector.consumeUIChunk({
    type: "tool-input-available",
    toolCallId: "create-1",
    toolName: "TaskCreate",
    input: { subject: "Inspect", activeForm: "Inspecting" },
  });
  collector.consumeUIChunk({
    type: "tool-output-available",
    toolCallId: "create-1",
    output: "Task #1 created successfully: Inspect",
  });
  collector.consumeUIChunk({
    type: "tool-input-available",
    toolCallId: "create-2",
    toolName: "TaskCreate",
    input: { subject: "Answer", activeForm: "Answering" },
  });
  collector.consumeUIChunk({
    type: "tool-output-available",
    toolCallId: "create-2",
    output: "Task #2 created successfully: Answer",
  });
  collector.consumeUIChunk({
    type: "tool-input-available",
    toolCallId: "update-1",
    toolName: "TaskUpdate",
    input: { taskId: "1", status: "in_progress" },
  });
  collector.consumeUIChunk({
    type: "tool-input-available",
    toolCallId: "update-2",
    toolName: "TaskUpdate",
    input: { taskId: "1", status: "completed" },
  });
  assert.equal(events.at(-1).plan.phases[0].tasks.length, 2);
  assert.equal(events.at(-1).plan.phases[0].tasks[0].content, "Inspect");
  assert.equal(events.at(-1).plan.phases[0].tasks[0].status, "completed");
  assert.equal(events.at(-1).plan.phases[0].tasks[1].status, "pending");
  assert.equal(events.at(-1).plan.source, "Tasks");
});

test("preserves OMP phases and richer blocked state over ACP fallback", () => {
  const events = [];
  const collector = createSubagentCapabilityCollector({
    provider: "omp",
    adapter: "omp-acp",
    messageId: "m4",
    emit: (event) => events.push(event),
    now: () => "2026-08-15T10:00:00Z",
  });
  collector.consumeOMPEnvelope({
    kind: "task-plan",
    payload: {
      source: "todo",
      phases: [
        {
          name: "Delivery",
          tasks: [{ content: "Wait for review", status: "blocked", blocker: "Reviewer" }],
        },
      ],
    },
  });
  collector.consumeHarnessEvent({
    type: "raw",
    rawValue: {
      sessionUpdate: "plan",
      entries: [{ content: "Wait for review", status: "pending" }],
    },
  });
  assert.equal(events.length, 1);
  assert.equal(events[0].plan.phases[0].name, "Delivery");
  assert.equal(events[0].plan.phases[0].tasks[0].status, "blocked");
  assert.equal(events[0].plan.phases[0].tasks[0].blocker, "Reviewer");
});

test("completes the OMP plan when ACP clears it", () => {
  const events = [];
  const collector = createSubagentCapabilityCollector({
    provider: "omp",
    adapter: "omp-acp",
    messageId: "m4-clear",
    emit: (event) => events.push(event),
    now: () => "2026-08-15T10:00:00Z",
  });
  collector.consumeHarnessEvent({
    type: "raw",
    rawValue: { sessionUpdate: "plan", entries: [{ content: "Inspect", status: "completed" }] },
  });
  collector.consumeHarnessEvent({ type: "raw", rawValue: { sessionUpdate: "plan", entries: [] } });
  assert.equal(events.length, 2);
  assert.equal(events[1].plan.state, "completed");
});

test("observes Codex todo_list before UI conversion and patches its bootstrap bridge", async () => {
  const capabilities = [];
  const forwarded = [];
  const collector = createSubagentCapabilityCollector({
    provider: "custom-codex",
    adapter: "codex",
    messageId: "m5",
    emit: (event) => capabilities.push(event),
    now: () => "2026-08-15T10:00:00Z",
  });
  const bridge = (await createCodex().getBootstrap()).files.find((file) =>
    file.path.endsWith("/bridge.mjs"),
  );
  const harness = observeHarnessCapabilities(
    {
      harnessId: "codex",
      builtinTools: {},
      async getBootstrap() {
        return {
          harnessId: "codex",
          bootstrapDir: ".x",
          commands: [],
          files: [{ path: ".x/bridge.mjs", content: bridge.content }],
        };
      },
      async doStart() {
        return {
          doPromptTurn(options) {
            options.emit({
              type: "raw",
              rawValue: {
                type: "item.updated",
                item: {
                  type: "todo_list",
                  items: [
                    { text: "Inspect", completed: false },
                    { text: "Ship", completed: false },
                  ],
                },
              },
            });
            return { done: Promise.resolve() };
          },
        };
      },
    },
    collector,
  );
  const recipe = await harness.getBootstrap();
  assert.match(recipe.files[0].content, /item\.type === "todo_list"/);
  const session = await harness.doStart({});
  session.doPromptTurn({ emit: (event) => forwarded.push(event) });
  assert.equal(forwarded.length, 1);
  assert.equal(capabilities[0].plan.phases[0].tasks[0].status, "in_progress");
  assert.equal(capabilities[0].plan.phases[0].tasks[1].status, "pending");
});

test("Codex tool snapshots update each agent by thread ID, not by tool call", () => {
  const agents = [];
  let timestamp = "2026-08-15T10:00:00Z";
  const collector = createSubagentCapabilityCollector({
    provider: "custom-codex",
    adapter: "codex",
    messageId: "response",
    emit: (event) => agents.push(event.subagent),
    now: () => timestamp,
  });
  const observe = (fields, type = "item.completed") =>
    collector.consumeHarnessEvent({
      type: "raw",
      rawValue: { type, item: { type: "collabAgentToolCall", ...fields } },
    });
  const spawn = { tool: "spawnAgent", prompt: "Review the README", model: "gpt-6.1-sol" };
  observe({ ...spawn, status: "inProgress", receiverThreadIds: [] }, "item.started");
  observe({ ...spawn, status: "failed", receiverThreadIds: [] });
  assert.equal(agents.length, 0);

  observe({
    ...spawn,
    id: "spawn-call",
    status: "completed",
    receiverThreadIds: ["scout"],
    agentsStates: { scout: { status: "pendingInit" } },
  });
  assert.deepEqual(agents[0], {
    id: "scout",
    provider: "custom-codex",
    messageId: "response",
    status: "pending",
    startedAt: timestamp,
    updatedAt: timestamp,
    task: spawn.prompt,
    model: spawn.model,
  });
  observe({
    tool: "wait",
    id: "wait-call",
    status: "completed",
    receiverThreadIds: ["scout", "tester", "missing"],
    agentsStates: {
      scout: { status: "completed", message: "Found the setup instructions\nNo gaps" },
      tester: { status: "errored", message: "Provider unavailable" },
      missing: { status: "notFound" },
    },
  });
  assert.deepEqual(
    agents.map(({ id, status }) => [id, status]),
    [
      ["scout", "pending"],
      ["scout", "completed"],
      ["tester", "failed"],
    ],
  );
  assert.equal(agents[1].task, spawn.prompt);
  assert.deepEqual(agents[1].recentOutput, ["Found the setup instructions", "No gaps"]);
  assert.equal(agents[2].error, "Provider unavailable");

  timestamp = "2026-08-15T10:01:00Z";
  observe({
    tool: "closeAgent",
    receiverThreadIds: ["scout"],
    agentsStates: { scout: { status: "shutdown" } },
  });
  assert.equal(agents.length, 3);
  observe({
    tool: "sendInput",
    receiverThreadIds: ["scout"],
    agentsStates: { scout: { status: "running" } },
  });
  assert.equal(agents[3].status, "running");
  assert.equal(agents[3].endedAt, undefined);
  assert.equal(agents[3].recentOutput, undefined);
});

test("Codex sub-agent activity reports named agents without duplicating notification pairs", () => {
  const agents = [];
  const collector = createSubagentCapabilityCollector({
    provider: "codex",
    messageId: "response",
    emit: (event) => agents.push(event.subagent),
  });
  const observe = (kind, agentThreadId, fields = {}) => {
    for (const type of ["item.started", "item.completed"]) {
      collector.consumeHarnessEvent({
        type: "raw",
        rawValue: { type, item: { type: "subAgentActivity", kind, agentThreadId, ...fields } },
      });
    }
  };
  observe("started", "scout", { agentPath: "/root/scout", model: "gpt-6.1-sol" });
  observe("started", "tester", { agentPath: "/root/tester" });
  observe("interacted", "scout");
  observe("completed", "scout", { model: null });
  observe("completed", "scout");
  observe("interrupted", "tester");
  assert.deepEqual(
    agents.map(({ id, status }) => [id, status]),
    [
      ["scout", "running"],
      ["tester", "running"],
      ["scout", "completed"],
      ["tester", "aborted"],
    ],
  );
  assert.equal(agents[2].name, "/root/scout");
  assert.equal(agents[2].model, "gpt-6.1-sol");
});

test("patches Codex stream errors into non-terminal notices with a terminal guard", async () => {
  const original = (await createCodex().getBootstrap()).files.find((file) =>
    file.path.endsWith("/bridge.mjs"),
  ).content;
  const harness = observeHarnessCapabilities(
    {
      harnessId: "codex",
      async getBootstrap() {
        return { files: [{ path: ".x/bridge.mjs", content: original }] };
      },
    },
    createSubagentCapabilityCollector({ provider: "codex", messageId: "m", emit: () => {} }),
  );
  const patched = (await harness.getBootstrap()).files[0].content;
  assert.match(
    patched,
    /if \(params\.willRetry === true\) emitStreamEvent\(\{ type: "error", message, willRetry: true \}\)/,
  );
  assert.match(
    patched,
    /if \(event\.willRetry === true\) \{[\s\S]*send\(\{ type: "raw", rawValue:/,
  );
  assert.match(patched, /message: "codex stream error"/);
  assert.match(patched, /if \(event\.type === "turn\.failed"\) \{\s+emitError/);
  // Patching is idempotent and fails closed when upstream moves the handler.
  const again = observeHarnessCapabilities(
    {
      harnessId: "codex",
      async getBootstrap() {
        return { files: [{ path: ".x/bridge.mjs", content: patched }] };
      },
    },
    undefined,
  );
  assert.equal((await again.getBootstrap()).files[0].content, patched);
  const moved = observeHarnessCapabilities(
    {
      harnessId: "codex",
      async getBootstrap() {
        return {
          files: [
            {
              path: ".x/bridge.mjs",
              content: original.replace(
                "if (params.willRetry === true) emitWarning({ message });",
                "",
              ),
            },
          ],
        };
      },
    },
    undefined,
  );
  await assert.rejects(moved.getBootstrap(), /Codex stream error handler/);
  // The app-server process must keep receiving the model provider overrides.
  const providerless = observeHarnessCapabilities(
    {
      harnessId: "codex",
      async getBootstrap() {
        return {
          files: [
            {
              path: ".x/bridge.mjs",
              content: original.replace(
                "const cliOverrides = [...providerCliOverrides, ",
                "const cliOverrides = [",
              ),
            },
          ],
        };
      },
    },
    undefined,
  );
  await assert.rejects(providerless.getBootstrap(), /Codex bridge provider configuration changed/);
});

test("parses Codex provider retry notices", () => {
  assert.deepEqual(
    parseProviderRetryNotice("Reconnecting... 2/5 (stream disconnected before completion)"),
    {
      state: "reconnecting",
      attempt: 2,
      maxAttempts: 5,
      message: "Reconnecting... 2/5 (stream disconnected before completion)",
    },
  );
  assert.deepEqual(
    parseProviderRetryNotice(
      "Reconnecting... waiting for network (Connection failed: error sending request)",
    ),
    {
      state: "waiting-for-network",
      message: "Reconnecting... waiting for network (Connection failed: error sending request)",
    },
  );
  assert.equal(parseProviderRetryNotice("HTTP 401: authentication_failed"), undefined);
  assert.equal(parseProviderRetryNotice(undefined), undefined);
  assert.equal(
    parseProviderRetryNotice(`Reconnecting... 1/5 (${"x".repeat(4000)})`).message.length,
    1024,
  );
});

test("reports Codex provider reconnects until the stream recovers", () => {
  const capabilities = [];
  const collector = createSubagentCapabilityCollector({
    provider: "codex",
    adapter: "codex",
    messageId: "m6",
    emit: (event) => capabilities.push(event),
    now: () => "2026-09-29T13:08:05Z",
  });
  const notice = (message) => ({ type: "raw", rawValue: { type: "error", message } });
  collector.consumeHarnessEvent({ type: "stream-start" });
  assert.deepEqual(capabilities, []);
  collector.consumeHarnessEvent(
    notice("Reconnecting... 1/5 (stream disconnected before completion)"),
  );
  collector.consumeHarnessEvent(
    notice("Reconnecting... 1/5 (stream disconnected before completion)"),
  );
  collector.consumeHarnessEvent(
    notice("Reconnecting... 2/5 (stream disconnected before completion)"),
  );
  // A non-retry stream error is only a warning; it neither sets nor clears status.
  collector.consumeHarnessEvent(notice("Model metadata for gpt-6-astra not found"));
  collector.consumeHarnessEvent({ type: "reasoning-start", id: "r1" });
  collector.consumeHarnessEvent({ type: "reasoning-delta", id: "r1", delta: "Back online" });
  assert.deepEqual(capabilities, [
    {
      id: "provider-status",
      operation: "replace",
      status: {
        state: "reconnecting",
        attempt: 1,
        maxAttempts: 5,
        message: "Reconnecting... 1/5 (stream disconnected before completion)",
        provider: "codex",
        messageId: "m6",
        updatedAt: "2026-09-29T13:08:05Z",
      },
    },
    {
      id: "provider-status",
      operation: "replace",
      status: {
        state: "reconnecting",
        attempt: 2,
        maxAttempts: 5,
        message: "Reconnecting... 2/5 (stream disconnected before completion)",
        provider: "codex",
        messageId: "m6",
        updatedAt: "2026-09-29T13:08:05Z",
      },
    },
    { id: "provider-status", operation: "clear" },
  ]);
});

test("makes bridge replay persistence fail closed and rejects sequence gaps", async () => {
  const source = `
  const cliOverrides = [...providerCliOverrides, ...trustedHook?.cliOverrides ?? []];
  const spawnOptions = { args: createCodexAppServerArgs({ cliOverrides }), };
  let eventLog = [];
  let seqCounter = 0;
  const flushEventsToDisk = async () => {
    const buf = diskBuffer;
    await appendFile(eventLogPath, buf).catch(() => {
    });
  };
  const scheduleEventFlush = () => {
    setImmediate(() => {
      void flushEventsToDisk().finally(resolve);
    });
  };
  try {
      eventLog = lines.map((line) => ({
        seq: JSON.parse(line).seq,
        line
      }));
      seqCounter = eventLog.at(-1)?.seq ?? 0;
    } catch {
      eventLog = [];
      seqCounter = 0;
    }
  async function start() {
    void writeFile(eventLogPath, "").catch(() => {
    });
  }
    if (item.type === "agent_message" && typeof item.text === "string") {
    if (event.type === "error") {
      emitError({
        error: event.message ?? "codex error",
        message: "codex stream error"
      });
      return;
    }
    for await (const event of events) {
      if (turn.abortSignal.aborted) break;
      emitStreamEvent(event);
    }
  } catch (err) {
  `;
  const harness = observeHarnessCapabilities(
    {
      harnessId: "codex",
      async getBootstrap() {
        return { files: [{ path: ".bootstrap/bridge.mjs", content: source }] };
      },
      async doStart() {
        return {};
      },
    },
    createSubagentCapabilityCollector({ provider: "codex", emit() {} }),
  );
  const recipe = await harness.getBootstrap();
  const patched = recipe.files[0].content;
  assert.match(patched, /item\.type === "todo_list"/);
  assert.match(patched, /await appendFile\(eventLogPath, buf\);/);
  assert.doesNotMatch(patched, /appendFile\(eventLogPath, buf\)\.catch/);
  assert.match(patched, /failed to persist bridge replay events/);
  assert.match(patched, /await writeFile\(eventLogPath, ""\);/);
  assert.match(patched, /non-contiguous bridge replay sequence/);
  assert.match(patched, /refusing to rerun an in-flight turn/);
});

test("supports the Pi host task-plan tool without duplicate snapshots", () => {
  const events = [];
  const collector = createSubagentCapabilityCollector({
    provider: "pi",
    messageId: "m6",
    emit: (event) => events.push(event),
    now: () => "2026-08-15T10:00:00Z",
  });
  const input = {
    explanation: "Two steps",
    tasks: [
      { content: "Inspect", status: "in_progress" },
      { content: "Answer", status: "pending" },
    ],
  };
  const result = collector.consumeBoardTaskPlan(input);
  collector.consumeUIChunk({
    type: "tool-input-available",
    toolCallId: "plan-1",
    toolName: "board_task_plan",
    input,
  });
  assert.equal(result.accepted, true);
  assert.equal(events.length, 1);
  assert.equal(events[0].plan.source, "board_task_plan");
});

test("tails complete NDJSON events", async () => {
  const dir = await mkdtemp(join(tmpdir(), "board-capabilities-"));
  try {
    const path = join(dir, "events.ndjson");
    await writeFile(path, "");
    const events = [];
    const tailer = createNDJSONTailer(path, (event) => events.push(event), 1000);
    await writeFile(path, '{"kind":"lifecycle","payload":{"id":"one"}}\n');
    await tailer.drain();
    assert.equal(events[0].payload.id, "one");
  } finally {
    await rm(dir, { recursive: true, force: true });
  }
});

test("drains a large OMP backlog incrementally and coalesces adjacent progress", async () => {
  const dir = await mkdtemp(join(tmpdir(), "board-capabilities-load-"));
  try {
    const path = join(dir, "events.ndjson");
    const task = "Review the repository carefully. ".repeat(80);
    const records = [
      JSON.stringify({
        kind: "lifecycle",
        payload: { id: "worker", status: "started", agent: "scout" },
      }),
    ];
    for (let index = 1; index <= 12_000; index += 1) {
      records.push(
        JSON.stringify({
          kind: "progress",
          payload: {
            id: "worker",
            task,
            progress: {
              id: "worker",
              status: "running",
              toolCount: index,
              durationMs: index * 150,
            },
          },
        }),
      );
    }
    records.push(
      JSON.stringify({
        kind: "lifecycle",
        payload: { id: "worker", status: "completed", agent: "scout" },
      }),
    );
    await writeFile(path, `${records.join("\n")}\n`);
    const events = [];
    const tailer = createNDJSONTailer(path, (event) => events.push(event), 1000);
    await tailer.drain();
    assert.equal(events.length, 3);
    assert.equal(events[1].payload.progress.toolCount, 12_000);
    assert.equal(events[2].payload.status, "completed");
  } finally {
    await rm(dir, { recursive: true, force: true });
  }
});

test("tails appended records without replaying earlier bytes", async () => {
  const dir = await mkdtemp(join(tmpdir(), "board-capabilities-append-"));
  try {
    const path = join(dir, "events.ndjson");
    await writeFile(path, '{"kind":"lifecycle","payload":{"id":"one"}}\n');
    const events = [];
    const tailer = createNDJSONTailer(path, (event) => events.push(event), 10);
    await new Promise((resolve) => setTimeout(resolve, 30));
    await appendFile(path, '{"kind":"lifecycle","payload":{"id":"two"}}\n');
    await tailer.drain();
    assert.deepEqual(
      events.map((event) => event.payload.id),
      ["one", "two"],
    );
  } finally {
    await rm(dir, { recursive: true, force: true });
  }
});

test("shows a Claude SendMessage resume as a subagent run of the current response", () => {
  const events = [];
  const collector = createSubagentCapabilityCollector({
    provider: "claude-code",
    messageId: "m-resume",
    emit: (event) => events.push(event),
    now: () => "2026-11-14T18:33:41Z",
  });
  collector.consumeUIChunk({
    type: "tool-input-available",
    toolCallId: "toolu_spawn",
    toolName: "Agent",
    input: {
      description: "A3: Kotlin core",
      prompt: "Implement it",
      subagent_type: "general-purpose",
    },
  });
  // Recorded Claude Code 0.3.317 Agent result envelope (abridged).
  collector.consumeUIChunk({
    type: "tool-output-available",
    toolCallId: "toolu_spawn",
    output: {
      status: "completed",
      agentId: "acbdace9f42500cbb",
      content: [
        { type: "text", text: "<tools-used-before-summary>Edit</tools-used-before-summary>\n" },
        { type: "text", text: "The Kotlin core side is done.\nAll tests pass." },
      ],
      canContinueAgent: true,
    },
  });
  assert.deepEqual(events.at(-1).subagent.recentOutput, [
    "<tools-used-before-summary>Edit</tools-used-before-summary>",
    "The Kotlin core side is done.",
    "All tests pass.",
  ]);
  collector.consumeUIChunk({
    type: "tool-input-available",
    toolCallId: "toolu_resume",
    toolName: "SendMessage",
    input: {
      to: "acbdace9f42500cbb",
      summary: "Fix create race and add core e2e test",
      message: "Follow-up for A3: fix the race.",
    },
  });
  assert.deepEqual(events.at(-1).subagent, {
    id: "toolu_resume",
    provider: "claude-code",
    messageId: "m-resume",
    status: "running",
    startedAt: "2026-11-14T18:33:41Z",
    parentToolCallId: "toolu_resume",
    name: "Fix create race and add core e2e test",
    agentType: "general-purpose",
    description: "Resumes A3: Kotlin core",
    task: "Follow-up for A3: fix the race.",
    updatedAt: "2026-11-14T18:33:41Z",
  });
  collector.consumeUIChunk({
    type: "tool-output-available",
    toolCallId: "toolu_resume",
    output: {
      success: true,
      message: "Resumed agent. Its final report is not in this message.",
      inlineHandback: {
        displayName: "acbdace",
        content: [{ type: "text", text: "Both items are done and all three checks pass." }],
      },
    },
  });
  assert.equal(events.at(-1).subagent.id, "toolu_resume");
  assert.equal(events.at(-1).subagent.status, "completed");
  assert.deepEqual(events.at(-1).subagent.recentOutput, [
    "Both items are done and all three checks pass.",
  ]);
});

test("names a resume of an earlier turn's agent from the call and ignores peer messages", () => {
  const events = [];
  const collector = createSubagentCapabilityCollector({
    provider: "claude-code",
    messageId: "m-later",
    emit: (event) => events.push(event),
    now: () => "2026-11-13T15:36:18Z",
  });
  for (const [toolCallId, to] of [
    ["toolu_peer_socket", "uds:/tmp/cc-socks/29789.sock"],
    ["toolu_peer_session", "c-7914d506f670088a1dc395f1-ec"],
    ["toolu_teammate", "dieter-52"],
  ]) {
    collector.consumeUIChunk({
      type: "tool-input-available",
      toolCallId,
      toolName: "SendMessage",
      input: { to, summary: "Seam note", message: "Agreed." },
    });
    collector.consumeUIChunk({
      type: "tool-output-available",
      toolCallId,
      output: { success: true },
    });
  }
  assert.equal(events.length, 0);

  collector.consumeUIChunk({
    type: "tool-input-available",
    toolCallId: "toolu_cross_turn",
    toolName: "SendMessage",
    input: { to: "a2cb21b20b3b80d9b", summary: "Wire remote folder browse", message: "Lead here." },
  });
  assert.equal(events.at(-1).subagent.name, "Wire remote folder browse");
  assert.equal(events.at(-1).subagent.agentType, "Agent");
  assert.equal(events.at(-1).subagent.description, "Resumes agent a2cb21b20b3b80d9b");
  collector.consumeUIChunk({
    type: "tool-output-error",
    toolCallId: "toolu_cross_turn",
    errorText: "Agent a2cb21b20b3b80d9b is no longer available",
  });
  assert.equal(events.at(-1).subagent.status, "failed");
  assert.equal(events.at(-1).subagent.error, "Agent a2cb21b20b3b80d9b is no longer available");
});
