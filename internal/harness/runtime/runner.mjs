import readline from "node:readline";
import { mkdir, readFile, realpath, writeFile } from "node:fs/promises";
import { homedir } from "node:os";
import { join } from "node:path";
import { fileURLToPath } from "node:url";
import { createLocalSandboxProvider } from "./local-sandbox.mjs";
import {
  createNDJSONTailer,
  createSubagentCapabilityCollector,
  observeHarnessCapabilities,
} from "./capabilities.mjs";
import { promptWithLocalAttachments } from "./local-attachments.mjs";
import { createClaudeDiagnosticTracker } from "./claude-resilience.mjs";
import {
  createLostHostToolDetector,
  hostToolDispatchTimeoutMs,
  lostHostToolFailure,
  lostHostToolNotice,
  lostHostToolPrompt,
  maxLostHostToolRetries,
} from "./lost-host-tool.mjs";

// Only Node built-ins and the light local modules above load before the mock
// fast path. The harness SDKs below are imported once a real turn needs them:
// their module graph dominates a worker's cold start (minutes on a loaded CI
// runner) and the mock harness uses none of it.
// Stdout is the worker protocol. Some harness bootstraps log package-manager
// progress with console.log; keep those diagnostics on stderr so a first-run
// install cannot corrupt the NDJSON stream consumed by Go.
const protocolWrite = process.stdout.write.bind(process.stdout);
const rawStderrWrite = process.stderr.write.bind(process.stderr);
const claudeDiagnostics = createClaudeDiagnosticTracker();
process.stderr.write = (chunk, encoding, callback) => {
  claudeDiagnostics.observeStderr(chunk, encoding);
  return rawStderrWrite(chunk, encoding, callback);
};
const consoleToStderr = (...values) =>
  process.stderr.write(
    `${values.map((value) => (typeof value === "string" ? value : JSON.stringify(value))).join(" ")}\n`,
  );
console.log = consoleToStderr;
console.info = consoleToStderr;
console.debug = consoleToStderr;
let exitPromise;
const send = (value) => {
  if (!exitPromise) return protocolWrite(`${JSON.stringify(value)}\n`);
};
const exitWorker = (exitCode) => {
  if (!exitPromise) {
    clearInterval(heartbeatTimer);
    // stdout is an asynchronous pipe. In particular, a suspended turn can
    // enqueue a continuation larger than the pipe buffer. process.exit() must
    // wait for every queued frame, or Go receives a truncated JSON checkpoint.
    // Stop accepting frames before the barrier so late stream/heartbeat events
    // cannot race it. The host retains its bounded shutdown/kill deadline.
    exitPromise = new Promise(() => {
      protocolWrite("", (error) => process.exit(error ? 1 : exitCode));
    });
  }
  return exitPromise;
};
const extraHarnessEnv = (process.env.DIETER_HARNESS_ENV || "")
  .split(",")
  .map((name) => name.trim())
  .filter((name) => /^[A-Za-z_][A-Za-z0-9_]*$/.test(name));

function harnessErrorMessage(error) {
  if (error instanceof Error && error.message?.trim()) return error.message.trim();
  if (typeof error === "string" && error.trim()) return error.trim();
  return getHarnessErrorMessage(error);
}
const input = readline.createInterface({ input: process.stdin, crlfDelay: Infinity });
// Readline emits every line of a chunk synchronously: keep the lines that
// follow the request (an early steer frame) until their listener exists.
const pendingLines = [];
const bufferLine = (value) => pendingLines.push(value);
const line = await new Promise((resolve) =>
  input.once("line", (first) => {
    input.on("line", bufferLine);
    resolve(first);
  }),
);
const request = JSON.parse(line);
const processBridge = request.backgroundProcessesEnabled
  ? (await import("./background-processes.mjs")).createProcessHostBridge(input, send)
  : undefined;
const codeReview = request.codeReviewEnabled ? await import("./code-review.mjs") : undefined;
const reviewBridge = codeReview?.createCodeReviewBridge(input, send);
const memory = request.memoryEnabled ? await import("./memory.mjs") : undefined;
const memoryBridge = memory?.createMemoryBridge(input, send);
// Agent channels: the daemon writes {"type":"steer","id","text"} lines while
// a turn runs; each is offered to the running turn and answered with a
// steer-result. The holder is declared before the SDK session exists.
// Frames that arrive while the worker is still starting wait for the session.
const steerTarget = { session: undefined, closed: false, mock: undefined, early: [] };
const steerFailureReason = (error) => {
  if (error?.name === "HarnessCapabilityUnsupportedError") return "unsupported";
  return /no running turn|no longer has the running turn/i.test(String(error?.message ?? ""))
    ? "no-running-turn"
    : "error";
};
const steerLine = (raw) => {
  let message;
  try {
    message = JSON.parse(raw);
  } catch {
    return;
  }
  if (message?.type !== "steer" || typeof message.id !== "string") return;
  const reply = (accepted, reason) =>
    send({ type: "steer-result", id: message.id, accepted, ...(reason ? { reason } : {}) });
  deliverSteer(String(message.text ?? ""), reply);
};
input.off("line", bufferLine);
if (request.steerEnabled === true) {
  input.on("line", steerLine);
  for (const value of pendingLines.splice(0)) steerLine(value);
}
function deliverSteer(text, reply) {
  if (steerTarget.closed) return reply(false, "no-running-turn");
  if (steerTarget.mock) return void steerTarget.mock(text, reply);
  const current = steerTarget.session;
  if (!current) return void steerTarget.early.push([text, reply]);
  current.experimental_steerTurn(text).then(
    () => reply(true),
    (error) => reply(false, steerFailureReason(error)),
  );
}
// Offers frames that arrived during startup once the session (or the mock
// harness) can take them.
function flushEarlySteers() {
  for (const [text, reply] of steerTarget.early.splice(0)) deliverSteer(text, reply);
}
if (!processBridge && !reviewBridge && !memoryBridge && request.steerEnabled !== true)
  input.close();
const adapter = request.adapter || request.harness;
if (typeof request.sessionId !== "string" || !/^[A-Za-z0-9._-]+$/.test(request.sessionId)) {
  throw new Error("invalid harness session ID");
}
const sandboxWorkDir = `workspaces/${request.sessionId}/repo`;
const sandbox = await createLocalSandboxProvider({
  root: request.runtimeRoot,
  projectPath: request.projectPath,
  workDir: sandboxWorkDir,
});
const sandboxSession = await sandbox.createSession();
const workspaceDirectory = join(request.runtimeRoot, sandboxWorkDir);
const expectedWorkspace = await realpath(request.projectPath);
const workspaceProbe = await sandboxSession.run({
  command: "pwd -P",
  workingDirectory: workspaceDirectory,
});
const actualWorkspace = workspaceProbe.stdout.trim();
if (workspaceProbe.exitCode !== 0 || actualWorkspace !== expectedWorkspace) {
  throw new Error(
    `harness workspace mismatch: expected ${expectedWorkspace}, resolved ${actualWorkspace || "<empty>"}`,
  );
}
// A provider-account turn carries the adapter's credential object: {} lets
// Claude Code use its own login in CLAUDE_CONFIG_DIR, Codex gets its token.
// Without one (null) the adapter keeps its own discovery.
function providerAuth(request) {
  return request.auth && typeof request.auth === "object" ? { auth: request.auth } : {};
}

// Plan limits the provider reports during a turn (Claude rate_limit_event,
// Codex account/rateLimits/updated) reach Dieter as provider-usage frames,
// at most one per second; the stream itself passes through unchanged.
let lastProviderUsageAt = 0;
function providerUsageFrom(part) {
  if (part?.type !== "raw") return undefined;
  const value = part.rawValue ?? part.raw ?? part.value;
  if (value?.type === "rate_limit_event" && value.rate_limit_info) return value;
  if (value?.method === "account/rateLimits/updated" && value.params) return value.params;
  if (value?.type === "account/rateLimits/updated" && value.rateLimits) return value;
  return undefined;
}
function observeProviderUsage(stream, observePart) {
  if (typeof stream?.pipeThrough !== "function") return stream;
  return stream.pipeThrough(
    new TransformStream({
      transform(part, controller) {
        observePart?.(part);
        const usage = providerUsageFrom(part);
        if (usage && Date.now() - lastProviderUsageAt >= 1000) {
          lastProviderUsageAt = Date.now();
          send({ type: "provider-usage", data: usage });
        }
        controller.enqueue(part);
      },
    }),
  );
}

// Provider accounts moved Codex threads from the operator's CODEX_HOME into
// Dieter's shared Codex home. A pre-move resume handle therefore has no rollout
// in the new home. This is the one resume failure for which starting a fresh
// thread is sound; every other app-server error must remain visible.
function isMissingCodexRollout(error) {
  const seen = new Set();
  let current = error;
  while (current != null && !seen.has(current)) {
    if (
      /Codex app-server thread\/resume failed: no rollout found for thread id [0-9a-f-]+/i.test(
        String(current?.message ?? current),
      )
    )
      return true;
    if (typeof current !== "object") return false;
    seen.add(current);
    current = current.cause;
  }
  return false;
}

const heartbeatTimer = setInterval(() => send({ type: "heartbeat" }), 5_000);
heartbeatTimer.unref?.();
send({ type: "heartbeat" });

const runtimePrompt = await promptWithLocalAttachments(request);
const capabilityCollector = createSubagentCapabilityCollector({
  provider: request.harness,
  adapter,
  messageId: request.responseMessageId,
  reconnect: (mcpServer) => send({ type: "mcp-reconnect", mcpServer }),
  emit: (capability) => send({ type: "capability", capability }),
});
let capabilityTailer;

async function codexContextWindow(model) {
  if (!model) return undefined;
  try {
    const root = process.env.CODEX_HOME || join(homedir(), ".codex");
    const cache = JSON.parse(await readFile(join(root, "models_cache.json"), "utf8"));
    const entry = cache.models?.find((item) => item.slug === model);
    const tokens = Number(entry?.context_window);
    const effectivePercent = Number(entry?.effective_context_window_percent ?? 100);
    return Number.isFinite(tokens) && tokens > 0
      ? Math.floor((tokens * effectivePercent) / 100)
      : undefined;
  } catch {
    return undefined;
  }
}

if (adapter === "strix") {
  // Strix runs as its own process per turn and needs none of the AI SDK
  // harness modules; see strix-runtime.mjs.
  const { runStrixTurn } = await import("./strix-runtime.mjs");
  let exitCode = 1;
  try {
    if (!process.env.DIETER_STRIX_BIN) throw new Error("the Strix executable is not installed");
    exitCode = await runStrixTurn({
      request,
      send,
      collector: capabilityCollector,
      executable: process.env.DIETER_STRIX_BIN,
    });
  } catch (error) {
    console.error(`strix turn failed: ${error?.stack || error}`);
    send({ type: "error", error: `Strix failed: ${error?.message || error}` });
    capabilityCollector.finalize("failed");
    capabilityCollector.finishTaskPlan("failed");
  }
  await sandbox.stopAll().catch(() => {});
  await exitWorker(exitCode);
}

if (request.harness === "mock") {
  const responseId = request.responseMessageId || `msg_${Date.now().toString(36)}`;
  const createdAt = new Date().toISOString();
  console.log("mock bootstrap diagnostic");
  protocolWrite("\nmock package installer diagnostic\n");
  let mockSteered;
  if (runtimePrompt.includes("mock-channel-steer") && request.steerEnabled === true) {
    // Deterministic steering for daemon tests: accept the first steer frame.
    mockSteered = new Promise((resolveSteer) => {
      steerTarget.mock = (text, reply) => {
        reply(true);
        steerTarget.mock = (_, again) => again(false, "no-running-turn");
        resolveSteer(text);
      };
    });
    flushEarlySteers();
    send({
      type: "chunk",
      chunk: { type: "start", messageId: responseId, messageMetadata: { createdAt } },
    });
    const steered = await Promise.race([
      mockSteered,
      new Promise((resolveDelay) => setTimeout(() => resolveDelay(""), 15_000)),
    ]);
    for (const chunk of [
      { type: "text-start", id: "text-steer" },
      { type: "text-delta", id: "text-steer", delta: `Mock steered: ${steered}` },
      { type: "text-end", id: "text-steer" },
      { type: "finish", finishReason: "stop", messageMetadata: { createdAt } },
    ])
      send({ type: "chunk", chunk });
    send({ type: "session", state: { type: "resume-session", data: { mock: true } } });
    await exitWorker(0);
  }
  const { mockCodeReviewTurn } = codeReview ?? (await import("./code-review.mjs"));
  if (
    await mockCodeReviewTurn({
      request,
      runtimePrompt,
      responseId,
      createdAt,
      send,
      bridge: reviewBridge,
      workspace: actualWorkspace,
    })
  ) {
    send({ type: "session", state: { type: "resume-session", data: { mock: true } } });
    await exitWorker(0);
  }
  if (
    memory &&
    (await memory.mockMemoryTurn({
      runtimePrompt,
      responseId,
      createdAt,
      send,
      bridge: memoryBridge,
    }))
  ) {
    send({ type: "session", state: { type: "resume-session", data: { mock: true } } });
    await exitWorker(0);
  }
  if (runtimePrompt === "mock-concurrent-workspace-write") {
    await new Promise((resolveDelay) => setTimeout(resolveDelay, 200));
    await sandboxSession.writeTextFile({
      path: join(workspaceDirectory, `.dieter-mock-${request.sessionId}`),
      content: `${actualWorkspace}\n`,
    });
  }
  capabilityCollector.consumeBoardTaskPlan({
    tasks: [
      { content: "Inspect the request", status: "completed" },
      {
        content: "Produce a verified response",
        status: "in_progress",
        activeForm: "Producing a verified response",
      },
    ],
  });
  for (const chunk of [
    { type: "start", messageId: responseId, messageMetadata: { createdAt } },
    { type: "start-step" },
    { type: "reasoning-start", id: "reasoning-1" },
    { type: "reasoning-delta", id: "reasoning-1", delta: "Inspecting the local workspace" },
    { type: "reasoning-end", id: "reasoning-1" },
    {
      type: "tool-input-available",
      toolCallId: "tool-1",
      toolName: "bash",
      input: { command: "pwd" },
    },
    {
      type: "tool-output-available",
      toolCallId: "tool-1",
      output: { exitCode: 0, output: actualWorkspace },
    },
    {
      type: "tool-input-available",
      toolCallId: "tool-2",
      toolName: "bash",
      input: { command: "git status --short" },
    },
    { type: "tool-output-available", toolCallId: "tool-2", output: { exitCode: 0, output: "" } },
    { type: "text-start", id: "text-1" },
    { type: "text-delta", id: "text-1", delta: `Mock harness received: ${runtimePrompt}` },
    { type: "text-end", id: "text-1" },
    { type: "finish-step", usage: { inputTokens: 120, outputTokens: 30, totalTokens: 150 } },
    {
      type: "message-metadata",
      messageMetadata: {
        createdAt,
        usage: { inputTokens: 120, outputTokens: 30, totalTokens: 150 },
        contextWindowTokens: 1000,
      },
    },
    {
      type: "finish",
      finishReason: "stop",
      messageMetadata: {
        createdAt,
        usage: { inputTokens: 120, outputTokens: 30, totalTokens: 150 },
        contextWindowTokens: 1000,
      },
    },
  ])
    send({ type: "chunk", chunk });
  capabilityCollector.consumeBoardTaskPlan({
    tasks: [
      { content: "Inspect the request", status: "completed" },
      { content: "Produce a verified response", status: "completed" },
    ],
  });
  capabilityCollector.finishTaskPlan("completed");
  send({ type: "session", state: { type: "resume-session", data: { mock: true } } });
  await exitWorker(0);
}

const [
  { HarnessAgent, getHarnessErrorMessage },
  { createPi },
  { VERSION: acpPackageVersion },
  { tool, toUIMessageStream },
  { z },
  { createLocalCodex },
  { claudeInactiveBuiltinTools, createLocalClaudeCode },
  { codexConfig, dshHome, ompACPArgs, ompConversationConfig, ompTurnFile },
  { createLocalOMP, ompSource },
  { createLocalDSH, dshContextUsage, dshEffortVariable, dshUserHomeVariable },
  { harnessDiagnosticErrorMessage },
  { createContentPresentationTool, contentPresentationInstructions },
  { createBackgroundProcessTools, backgroundProcessInstructions },
  { createMessageMetadataTracker },
  {
    claudeAuthFailureMessage,
    claudeAuthFailureText,
    createClaudeTurnSummary,
    needsClaudeDelegationFollowUp,
    observeClaudeTurnChunk,
    retryClaudeAuthFailure,
    retryEmptyClaudeResume,
  },
  { isACPImplementationMismatch, prepareOMPLaunch },
] = await Promise.all([
  import("@ai-sdk/harness/agent"),
  import("@ai-sdk/harness-pi"),
  import("./acp-runtime.mjs"),
  import("ai"),
  import("zod"),
  import("./codex-runtime.mjs"),
  import("./claude-runtime.mjs"),
  import("./provider-options.mjs"),
  import("./omp-runtime.mjs"),
  import("./dsh-runtime.mjs"),
  import("./harness-errors.mjs"),
  import("./content-presentation.mjs"),
  import("./background-processes.mjs"),
  import("./usage-metadata.mjs"),
  import("./claude-resilience.mjs"),
  import("./omp-launch.mjs"),
]);

let harness;
switch (adapter) {
  case "codex":
    harness = createLocalCodex({
      reasoningEffort: request.effort || undefined,
      webSearch: request.webSearch === true,
      codexConfig: {
        ...codexConfig(request),
        ...Object.fromEntries(
          (request.blockedMCP ?? []).map((name) => [`mcp_servers.${name}.enabled`, false]),
        ),
      },
      ...providerAuth(request),
    });
    break;
  case "claude-code":
    harness = createLocalClaudeCode({
      effort: request.effort || undefined,
      ...providerAuth(request),
    });
    break;
  case "pi":
    harness = createPi({
      thinkingLevel: request.effort || undefined,
      agentDir: process.env.PI_AGENT_DIR || join(homedir(), ".pi", "agent"),
    });
    break;
  case "omp-acp": {
    const capabilityRoot = join(request.runtimeRoot, "capabilities");
    const capabilityFile = join(capabilityRoot, `${request.sessionId}.ndjson`);
    await mkdir(capabilityRoot, { recursive: true, mode: 0o700 });
    await writeFile(capabilityFile, "", { mode: 0o600 });
    capabilityTailer = createNDJSONTailer(capabilityFile, (event) =>
      capabilityCollector.consumeOMPEnvelope(event),
    );
    process.env.DIETER_OMP_CAPABILITY_FILE = capabilityFile;
    const ompLaunch = await prepareOMPLaunch({
      runtimeRoot: request.runtimeRoot,
      sessionId: request.sessionId,
      hookSource: fileURLToPath(new URL("./omp-capabilities-hook.mjs", import.meta.url)),
      config: ompConversationConfig(request),
      turn: ompTurnFile(request),
    });
    process.env.DIETER_OMP_TURN_FILE = ompLaunch.turnPath;
    harness = createLocalOMP({
      harnessId: "omp",
      source: ompSource(),
      executable: "omp",
      args: ompACPArgs(ompLaunch),
      // The turn's model reaches OMP through ACP's model option on every
      // turn, so a model change keeps the launch, and the session, intact.
      modelMapping: { type: "session-config-option", path: "model" },
      // OMP's token helper (`dieter provider token --turn`, rendered into the
      // managed models.yml) reaches the daemon with the turn's identity.
      forwardEnv: [
        "HOME",
        "PI_CODING_AGENT_DIR",
        "PI_NATIVE_VARIANT",
        "DIETER_OMP_CAPABILITY_FILE",
        "DIETER_OMP_TURN_FILE",
        "DIETER_HOME",
        "DIETER_CARD_ID",
        "DIETER_TURN_TOKEN",
        ...extraHarnessEnv,
      ],
    });
    break;
  }
  case "dsh-acp": {
    // The bridge starts DSH with a private HOME; keep the user's DSH home.
    process.env.DSH_HOME = dshHome();
    // DSH's ACP launcher applies the turn's reasoning level before the
    // session's first prompt; empty keeps the model's configured level.
    process.env[dshEffortVariable] = request.effort || "";
    // It also restores the user's home for DSH and the commands it runs.
    process.env[dshUserHomeVariable] = process.env.HOME || homedir();
    // Like Codex and Claude Code in Dieter, DSH runs without its own sandbox
    // (danger-full-access, no approvals) unless the daemon's environment
    // sets DSH_PERMISSION_MODE.
    process.env.DSH_PERMISSION_MODE =
      process.env.DSH_PERMISSION_MODE?.trim() || "danger-full-access";
    harness = createLocalDSH({
      // DSH reports implementation-owned tools through ACP's generic tool
      // surface. Mark them dynamic so the AI SDK UI converter does not try to
      // validate them against Dieter's host-tool catalog; retain the original
      // title/rawInput here before the bridge assigns a fallback tool name.
      isMcpToolCall: (toolCall) => {
        capabilityCollector.consumeACPToolCall(toolCall);
        return true;
      },
      forwardEnv: [
        "HOME",
        "DSH_HOME",
        dshEffortVariable,
        dshUserHomeVariable,
        "DEEPSEEK_API_KEY",
        "DEEPSEEK_BASE_URL",
        "DEEPSEEK_SEARCH_BASE_URL",
        "DSH_PERMISSION_MODE",
        "DSH_TOOLS_MODE",
        "DSH_TELEMETRY_MODE",
        "DSH_TELEMETRY_DISABLED",
        "DSH_TELEMETRY_OTLP_URL",
        "NODE_EXTRA_CA_CERTS",
        "NODE_USE_ENV_PROXY",
        "HTTP_PROXY",
        "HTTPS_PROXY",
        "NO_PROXY",
        ...extraHarnessEnv,
      ],
    });
    break;
  }
  default:
    throw new Error(`unsupported harness adapter: ${adapter}`);
}

const controller = new AbortController();
let session;
// A suspension must not checkpoint the gap between destroying a stale session
// and starting the replacement turn. Resolve only once that turn is ready.
let sessionReplacement;
let suspending = false;
let suspendPromise;
let interruptExitCode;
let settleWorker;
const workerSettled = new Promise((resolve) => {
  settleWorker = resolve;
});
let forcedExitTimer;
const closeSession = async () => {
  steerTarget.closed = true;
  flushEarlySteers();
  if (!session) return;
  const current = session;
  session = undefined;
  const state = await current.stop();
  send({ type: "session", state });
};
const interrupt = (exitCode) => {
  if (interruptExitCode != null || suspending) return;
  interruptExitCode = exitCode;
  controller.abort(new Error("agent turn interrupted"));
  // Let the stream unwind before stop(). Calling stop() while the Harness
  // session still owns an active turn deliberately creates a continuation and
  // leaves bridge-backed providers alive. The timer is only a final guard for
  // an adapter that never settles after abort.
  forcedExitTimer = setTimeout(() => {
    void sandbox.stopAll().finally(() => exitWorker(exitCode));
  }, 8_000);
  forcedExitTimer.unref?.();
  void workerSettled.finally(() => exitWorker(exitCode));
};
const suspend = async () => {
  steerTarget.closed = true;
  flushEarlySteers();
  await sessionReplacement;
  if (session) {
    try {
      const state = await session.detach();
      send({ type: "session", state });
    } catch (error) {
      console.error(`failed to suspend harness session: ${harnessErrorMessage(error)}`);
      process.exitCode = 1;
    }
  } else {
    console.error("failed to suspend harness session: no active session to checkpoint");
    process.exitCode = 1;
  }
  await capabilityTailer?.drain();
};
process.once("SIGTERM", () => interrupt(143));
process.once("SIGINT", () => interrupt(130));
process.once("SIGUSR1", () => {
  suspending = true;
  suspendPromise = suspend();
  void suspendPromise.finally(() => exitWorker(process.exitCode || 0));
});

try {
  const piTaskPlanTool = tool({
    description:
      "Replace Dieter's visible progress checklist for the current response. Call this before multi-step work and after each task status changes.",
    inputSchema: z.object({
      explanation: z.string().optional(),
      tasks: z
        .array(
          z.object({
            content: z.string().min(1),
            activeForm: z.string().optional(),
            status: z.enum(["pending", "in_progress", "completed", "blocked", "abandoned"]),
            blocker: z.string().optional(),
          }),
        )
        .min(1),
    }),
    execute: async (input) => capabilityCollector.consumeBoardTaskPlan(input),
  });
  const taskPlanInstructions =
    adapter === "pi"
      ? "For any task with two or more meaningful steps, use board_task_plan before starting and after every status change. Keep exactly one task in_progress at a time and mark all finished tasks completed before answering."
      : "";
  const contentTools = request.contentPresentationEnabled
    ? { present_content: createContentPresentationTool(request, send) }
    : {};
  const processTools = processBridge
    ? createBackgroundProcessTools(request, processBridge.call)
    : {};
  const reviewTools = reviewBridge
    ? codeReview.createCodeReviewTool(request, reviewBridge.call, { tool, z })
    : {};
  const memoryTools = memoryBridge
    ? memory.createMemoryTools(request, memoryBridge.call, { tool, z })
    : {};
  const instructions = [
    request.instructions,
    taskPlanInstructions,
    request.contentPresentationEnabled ? contentPresentationInstructions(request) : "",
    processBridge ? backgroundProcessInstructions(request) : "",
    reviewBridge ? codeReview.codeReviewInstructions(request) : "",
    memoryBridge ? memory.memoryInstructions(request) : "",
  ]
    .filter(Boolean)
    .join("\n\n");
  const createAgent = (candidateHarness, model) =>
    new HarnessAgent({
      harness: observeHarnessCapabilities(candidateHarness, capabilityCollector),
      model,
      instructions: instructions || undefined,
      tools: {
        ...contentTools,
        ...processTools,
        ...reviewTools,
        ...memoryTools,
        ...(adapter === "pi" ? { board_task_plan: piTaskPlanTool } : {}),
      },
      permissionMode: "allow-all",
      sandboxConfig: { workDir: sandboxWorkDir },
      ...(adapter === "claude-code"
        ? { inactiveTools: claudeInactiveBuiltinTools(candidateHarness) }
        : {}),
    });
  let agent = createAgent(harness, request.model || undefined);
  const sessionOptions = {
    sessionId: request.sessionId,
    sandboxSession,
    abortSignal: controller.signal,
  };
  const incompleteACPSession =
    (adapter === "omp-acp" || adapter === "dsh-acp") &&
    request.session &&
    !request.session.data?.acpSessionId;
  if (request.continue && request.session?.continueFrom) {
    sessionOptions.continueFrom = request.session.continueFrom;
  } else if (request.session && !incompleteACPSession) {
    // stop() during an interrupted turn returns a resumable session with a
    // nested continueFrom state. Dieter's queued message replaces that turn;
    // retain the ACP session but deliberately discard the unfinished turn.
    const { continueFrom: _discardedTurn, ...resumeFrom } = request.session;
    sessionOptions.resumeFrom = resumeFrom;
  }
  const acpHarnessName =
    adapter === "omp-acp" ? "Oh My Pi" : adapter === "dsh-acp" ? "DeepSeek Harness" : "";
  let acpFreshSession = false;
  if (acpHarnessName && (sessionOptions.resumeFrom || sessionOptions.continueFrom)) {
    try {
      session = await agent.createSession(sessionOptions);
    } catch (error) {
      // A session from an earlier launch (another agent version, directory
      // or launch arguments) cannot attach. Continue in a new session.
      if (!isACPImplementationMismatch(error) || request.continue) throw error;
      console.error(
        `${acpHarnessName} session from an earlier launch cannot resume; starting a new one`,
      );
      const {
        resumeFrom: _oldSession,
        continueFrom: _oldContinuation,
        ...freshOptions
      } = sessionOptions;
      session = await agent.createSession(freshOptions);
      acpFreshSession = true;
    }
  } else {
    session = await agent.createSession(sessionOptions);
  }
  steerTarget.session = session;
  flushEarlySteers();
  const createdAt = new Date().toISOString();
  const contextWindowTokens =
    request.contextWindow ||
    (adapter === "codex" ? await codexContextWindow(request.model) : undefined);
  // DSH reports how full its context is itself.
  let dshContext;
  let claudeDelegationSeen = false;
  let claudeFinalTextSeen = false;
  let claudeAuthRetried = false;
  const emitChunk = (chunk) => {
    capabilityCollector.consumeUIChunk(chunk);
    send({ type: "chunk", chunk });
  };
  // A Dieter host tool call that Claude Code started but that never reached
  // this worker stops the stream; the session resumes (lost-host-tool.mjs).
  const dispatchTimeoutMs =
    Number.isFinite(request.hostToolDispatchTimeoutMs) && request.hostToolDispatchTimeoutMs > 0
      ? request.hostToolDispatchTimeoutMs
      : hostToolDispatchTimeoutMs;
  async function streamResult(result, summary, diagnosticTurn) {
    const messageMetadata = createMessageMetadataTracker({
      createdAt,
      contextWindowTokens,
      ...(adapter === "dsh-acp" ? { contextUsage: () => dshContext } : {}),
      reportModelId: adapter === "claude-code",
    });
    const lostHostTool =
      adapter === "claude-code"
        ? createLostHostToolDetector({ timeoutMs: dispatchTimeoutMs })
        : undefined;
    const lostHostToolTimer = lostHostTool
      ? setInterval(
          () => {
            const lost = lostHostTool.lost();
            if (!lost || summary.lostHostTool) return;
            summary.lostHostTool = lost;
            summary.abortAttempt?.();
          },
          Math.min(5000, Math.max(20, Math.floor(dispatchTimeoutMs / 4))),
        )
      : undefined;
    lostHostToolTimer?.unref?.();
    const stream = toUIMessageStream({
      stream: observeProviderUsage(result.stream, (part) => {
        if (part?.type === "error") summary.streamError = part.error;
        if (adapter === "dsh-acp") dshContext = dshContextUsage(part) ?? dshContext;
        lostHostTool?.observe(part);
      }),
      onError: harnessErrorMessage,
      generateMessageId: () => request.responseMessageId,
      messageMetadata,
    });
    try {
      await consumeUIStream(stream, summary, diagnosticTurn);
    } finally {
      if (lostHostToolTimer) clearInterval(lostHostToolTimer);
    }
  }
  async function consumeUIStream(stream, summary, diagnosticTurn) {
    for await (let chunk of stream) {
      if (summary.skipStart && chunk.type === "start") continue;
      // The stopped attempt's ending belongs to no answer: the resumed stream
      // continues the same response.
      if (summary.lostHostTool && ["abort", "finish", "error"].includes(chunk.type)) continue;
      // The Go host owns the semantic distinction between a user interrupt
      // and a process-restart suspension. Suppress the SDK's local abort frame
      // here; Dieter appends one for a real cancel, while a restart preserves
      // the in-flight message, task plan, and subagents for continuation.
      if (controller.signal.aborted && chunk.type === "abort") continue;
      if (adapter === "claude-code") {
        const authFailure = claudeAuthFailureText(chunk);
        if (authFailure && !controller.signal.aborted) {
          if (!claudeAuthRetried) {
            // Hold the error: a fresh Claude process usually reads renewed
            // credentials, so resume the durable session once before failing.
            summary.authFailure = authFailure;
            continue;
          }
          chunk = { ...chunk, errorText: claudeAuthFailureMessage(authFailure) };
          // The account's login on this machine was rejected twice: Dieter
          // marks it expired so the apps offer to sign in again.
          send({ type: "auth-failure", reason: authFailure });
        }
        if (observeClaudeTurnChunk(summary, chunk))
          claudeDiagnostics.observeActivity(diagnosticTurn);
        if (
          chunk.type === "tool-input-available" &&
          ["agent", "task"].includes(String(chunk.toolName || "").toLowerCase())
        )
          claudeDelegationSeen = true;
        if (claudeDelegationSeen && chunk.type === "text-delta" && String(chunk.delta || "").trim())
          claudeFinalTextSeen = true;
      }
      if (summary.deferredChunks) {
        summary.deferredChunks.push(chunk);
        // A missing rollout fails immediately after the UI stream's synthetic
        // start. Once real output arrives, this is a normal resumed turn and
        // can stream without buffering the rest of it.
        if (chunk.type === "start" || chunk.type === "error") continue;
        for (const deferred of summary.deferredChunks) emitChunk(deferred);
        summary.deferredChunks = undefined;
        continue;
      }
      emitChunk(chunk);
    }
  }
  async function runStream(
    start,
    { deferInitialError = false, skipStart = false, onStarted } = {},
  ) {
    const summary = createClaudeTurnSummary();
    summary.skipStart = skipStart;
    if (deferInitialError) summary.deferredChunks = [];
    // One attempt can be stopped (a lost host tool call) without cancelling
    // the turn; cancelling the turn stops every attempt.
    const attempt = new AbortController();
    summary.abortAttempt = () => attempt.abort(new Error("host tool call lost"));
    const signal = AbortSignal.any([controller.signal, attempt.signal]);
    const diagnosticTurn = adapter === "claude-code" ? claudeDiagnostics.beginTurn() : undefined;
    let streamError;
    try {
      const result = await start(signal);
      onStarted?.();
      await streamResult(result, summary, diagnosticTurn);
    } catch (error) {
      streamError = error;
    }
    const providerFailure = diagnosticTurn ? claudeDiagnostics.endTurn(diagnosticTurn) : undefined;
    // The stopped attempt's abort is expected; the caller resumes the session.
    if (summary.lostHostTool && !controller.signal.aborted) return summary;
    if (providerFailure)
      throw new Error(providerFailure, streamError ? { cause: streamError } : undefined);
    if (streamError) throw streamError;
    return summary;
  }
  async function streamPrompt(prompt, options) {
    return runStream((abortSignal) => agent.stream({ session, prompt, abortSignal }), options);
  }
  let lostHostToolRetries = 0;
  // Resume the session after a lost host tool call, at most twice per turn,
  // within the same response.
  async function recoverLostHostTool(summary) {
    while (summary?.lostHostTool && !controller.signal.aborted && !suspending) {
      const { toolName } = summary.lostHostTool;
      if (lostHostToolRetries >= maxLostHostToolRetries)
        throw new Error(lostHostToolFailure(toolName));
      lostHostToolRetries += 1;
      console.error(
        `claude-code lost the ${toolName} host tool call; resuming the session (${lostHostToolRetries}/${maxLostHostToolRetries})`,
      );
      const noticeId = `${request.responseMessageId}-lost-host-tool-${lostHostToolRetries}`;
      emitChunk({ type: "text-start", id: noticeId });
      emitChunk({ type: "text-delta", id: noticeId, delta: lostHostToolNotice(toolName) });
      emitChunk({ type: "text-end", id: noticeId });
      summary = await streamPrompt(lostHostToolPrompt(toolName), { skipStart: true });
    }
    return summary;
  }
  const streamPromptRecovering = async (prompt, options) =>
    recoverLostHostTool(await streamPrompt(prompt, options));
  let primarySummary;
  if (request.continue) {
    if (!sessionOptions.continueFrom)
      throw new Error("Dieter restart recovery is missing the suspended turn continuation");
    primarySummary = await runStream((abortSignal) =>
      agent.continueStream({ session, abortSignal }),
    );
  } else {
    const mayNeedFreshCodexThread = adapter === "codex" && Boolean(sessionOptions.resumeFrom);
    const prompt = acpFreshSession
      ? `Dieter moved this conversation to a new ${acpHarnessName} session. You do not have the earlier conversation context. If the latest request depends on missing context, ask the user for the specific information needed instead of guessing.\n\nLatest user message:\n` +
        runtimePrompt
      : runtimePrompt;
    primarySummary = await streamPrompt(prompt, {
      deferInitialError: mayNeedFreshCodexThread,
    });
    if (
      mayNeedFreshCodexThread &&
      primarySummary.deferredChunks &&
      isMissingCodexRollout(primarySummary.streamError) &&
      !controller.signal.aborted &&
      !suspending
    ) {
      console.error("Codex rollout is unavailable in Dieter's Codex home; starting a fresh thread");
      primarySummary.deferredChunks = undefined;
      emitChunk({
        type: "start",
        messageId: request.responseMessageId,
        messageMetadata: { createdAt },
      });
      const noticeId = `${request.responseMessageId}-codex-thread-reset`;
      emitChunk({ type: "text-start", id: noticeId });
      emitChunk({
        type: "text-delta",
        id: noticeId,
        delta:
          "Codex could not restore its previous thread. Starting a new thread without the earlier conversation context; your history remains visible in Dieter.\n\n",
      });
      emitChunk({ type: "text-end", id: noticeId });
      let replacementReady;
      sessionReplacement = new Promise((resolve) => {
        replacementReady = resolve;
      });
      steerTarget.session = undefined;
      const staleSession = session;
      session = undefined;
      try {
        await staleSession.destroy();
        const {
          resumeFrom: _oldResume,
          continueFrom: _oldContinuation,
          ...freshOptions
        } = sessionOptions;
        session = await agent.createSession(freshOptions);
        steerTarget.session = session;
        flushEarlySteers();
        const recoveryPrompt =
          "Dieter could not restore the previous Codex thread. This is a fresh thread and you do not have the earlier conversation context. If the latest request depends on missing context, ask the user for the specific information needed instead of guessing.\n\nLatest user message:\n" +
          runtimePrompt;
        primarySummary = await streamPrompt(recoveryPrompt, {
          skipStart: true,
          onStarted: replacementReady,
        });
      } finally {
        replacementReady();
        sessionReplacement = undefined;
      }
    } else if (primarySummary.deferredChunks) {
      for (const deferred of primarySummary.deferredChunks) emitChunk(deferred);
      primarySummary.deferredChunks = undefined;
    }
  }
  primarySummary = await recoverLostHostTool(primarySummary);
  if (primarySummary.authFailure && !controller.signal.aborted) {
    claudeAuthRetried = true;
    console.error(
      `claude-code authentication failed; resuming the session once: ${primarySummary.authFailure}`,
    );
    primarySummary =
      (await retryClaudeAuthFailure({
        adapter,
        authFailure: primarySummary.authFailure,
        retry: streamPromptRecovering,
      })) ?? primarySummary;
  }
  primarySummary = await retryEmptyClaudeResume({
    adapter,
    hasResumeSession: Boolean(request.session),
    continuing: request.continue === true,
    firstSummary: primarySummary,
    retry: streamPromptRecovering,
  });
  // Continue the same durable session once and keep one logical UI response.
  if (
    needsClaudeDelegationFollowUp({
      adapter,
      delegationSeen: claudeDelegationSeen,
      finalTextSeen: claudeFinalTextSeen,
      aborted: controller.signal.aborted,
      summary: primarySummary,
    })
  ) {
    await streamPromptRecovering(
      "Continue the current task. Use the completed subagent results and provide the final answer requested by the user. Do not launch replacement subagents unless one failed.",
    );
  }
  if (suspending) {
    await suspendPromise;
  } else {
    await closeSession();
    await capabilityTailer?.drain();
    if (controller.signal.aborted) {
      capabilityCollector.finalize("aborted");
      capabilityCollector.finishTaskPlan("aborted");
    } else {
      // Stopping the session ends the Codex app-server and with it any child
      // agent the turn left running; do not leave those shown as running.
      if (adapter === "codex") capabilityCollector.finalize("aborted");
      // A DSH prompt settles only after the subagents it started finish.
      if (adapter === "dsh-acp") capabilityCollector.finalize("completed");
      capabilityCollector.finishTaskPlan("completed");
    }
  }
} catch (error) {
  if (suspending) {
    await suspendPromise;
    await exitWorker(process.exitCode || 0);
  }
  if (!controller.signal.aborted) {
    console.error(harnessDiagnosticErrorMessage(error));
    send({ type: "error", error: harnessErrorMessage(error) });
  }
  try {
    await closeSession();
  } catch (stopError) {
    if (!controller.signal.aborted)
      console.error(`failed to stop harness session: ${harnessErrorMessage(stopError)}`);
  }
  await capabilityTailer?.drain();
  capabilityCollector.finalize(controller.signal.aborted ? "aborted" : "failed");
  capabilityCollector.finishTaskPlan(controller.signal.aborted ? "aborted" : "failed");
  process.exitCode = controller.signal.aborted ? (interruptExitCode ?? 130) : 1;
} finally {
  processBridge?.dispose();
  input.close();
  // The host keeps this pipe open for correlated tool replies. Releasing the
  // readline interface alone can leave its underlying pipe referenced.
  process.stdin.destroy();
  if (forcedExitTimer != null) clearTimeout(forcedExitTimer);
  clearInterval(heartbeatTimer);
  if (!suspending) {
    try {
      await sandbox.stopAll();
    } catch (error) {
      console.error(`failed to stop harness child processes: ${harnessErrorMessage(error)}`);
    }
  }
  settleWorker();
}
