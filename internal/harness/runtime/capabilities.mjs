import { open } from "node:fs/promises";
import { createTerminalStepReconciler } from "./stream-reconciliation.mjs";

const terminalStatuses = new Set(["completed", "failed", "aborted"]);
const codexAgentStatuses = new Map([
  ["pendingInit", "pending"],
  ["running", "running"],
  ["completed", "completed"],
  ["errored", "failed"],
  ["interrupted", "aborted"],
  ["shutdown", "aborted"],
]);
const codexActivityStatuses = new Map([
  ["started", "running"],
  ["completed", "completed"],
  ["interrupted", "aborted"],
]);
const maxCodexAgentTextLength = 8_192;
const terminalPlanStates = new Set(["completed", "stopped", "failed", "aborted"]);
const progressHeartbeatMs = 60_000;
const tailerReadChunkBytes = 256 * 1024;

function compactLines(value, limit = 5) {
  const text = typeof value === "string" ? value : value == null ? "" : JSON.stringify(value);
  return text
    .split("\n")
    .map((line) => line.trim())
    .filter(Boolean)
    .slice(-limit);
}

function clean(value) {
  return JSON.parse(JSON.stringify(value));
}

// Claude Code's Agent result, and a resumed agent's SendMessage result, are
// envelopes whose report is a list of text blocks. Show the report.
function agentReportText(output) {
  if (!output || typeof output !== "object") return output;
  const blocks = Array.isArray(output.content)
    ? output.content
    : Array.isArray(output.inlineHandback?.content)
      ? output.inlineHandback.content
      : undefined;
  const text = (blocks ?? [])
    .filter((block) => block?.type === "text" && typeof block.text === "string")
    .map((block) => block.text)
    .join("\n");
  return text || output;
}

// An ACP tool result as the bridge reports it: content blocks, often text.
function acpToolText(output) {
  if (typeof output === "string") return output;
  const blocks = Array.isArray(output)
    ? output
    : Array.isArray(output?.content)
      ? output.content
      : [];
  return blocks
    .map((block) => (block?.type === "content" ? block.content : block))
    .filter((block) => block?.type === "text" && typeof block.text === "string")
    .map((block) => block.text)
    .join("\n");
}

// DSH's list_agents reports one child per line: "name [state] — description".
const dshAgentStates = new Map([
  ["running", "running"],
  ["active", "running"],
  ["pending", "running"],
  ["inactive", "completed"],
  ["idle", "completed"],
  ["completed", "completed"],
  ["done", "completed"],
  ["failed", "failed"],
  ["error", "failed"],
  ["interrupted", "aborted"],
  ["cancelled", "aborted"],
  ["canceled", "aborted"],
  ["stopped", "aborted"],
]);
const dshSpawnTools = new Set(["subagent", "subagent_fork"]);
const dshAgentTools = new Set([...dshSpawnTools, "send_message", "interrupt_agent", "list_agents"]);

// Claude Code names its subagents "a" + 16 hex digits. SendMessage also
// reaches teammates and other sessions (uds:…, c-…, names); only an agent id
// resumes one of the conversation's subagents.
const claudeAgentIdPattern = /^a[0-9a-f]{16}$/;

const maxProviderNoticeLength = 1024;

/**
 * Parse Codex's transient provider retry notice. Codex formats these as
 * "Reconnecting... 2/5" or "Reconnecting... waiting for network", and codex
 * exec appends " (details)". Other stream errors are not retry notices.
 */
export function parseProviderRetryNotice(message) {
  if (typeof message !== "string") return undefined;
  const text = message.trim();
  const match = text.match(/^Reconnecting\.\.\.(?:\s+(\d+)\/(\d+))?/);
  if (!match) return undefined;
  return clean({
    state: /^Reconnecting\.\.\.\s+waiting for network/.test(text)
      ? "waiting-for-network"
      : "reconnecting",
    attempt: match[1] ? Number(match[1]) : undefined,
    maxAttempts: match[2] ? Number(match[2]) : undefined,
    message:
      text.length <= maxProviderNoticeLength
        ? text
        : `${text.slice(0, maxProviderNoticeLength - 1)}…`,
  });
}

export function createSubagentCapabilityCollector({
  provider,
  adapter = provider,
  messageId,
  reconnect,
  emit,
  now = () => new Date().toISOString(),
}) {
  const subagents = new Map();
  const emittedSubagents = new Map();
  const claudeToolNames = new Map();
  const claudeTaskCreates = new Map();
  const claudeTasks = new Map();
  // agentId → identity of Agent calls this worker saw, for SendMessage resumes.
  const claudeAgents = new Map();
  const claudeResumes = new Set();
  // DSH tool calls this worker saw (id → tool and input), and the Dieter
  // subagent of each DSH agent name.
  const dshToolCalls = new Map();
  const dshAgents = new Map();
  let claudeTaskSequence = 0;
  let taskPlan;
  let taskPlanFingerprint = "";
  let taskPlanRevision = 0;
  let providerStatusFingerprint = "";

  function normalizeTaskStatus(status) {
    if (
      status === "in_progress" ||
      status === "inProgress" ||
      status === "in-progress" ||
      status === "running"
    )
      return "in_progress";
    if (status === "completed" || status === "done") return "completed";
    if (status === "blocked") return "blocked";
    if (status === "abandoned" || status === "cancelled" || status === "canceled")
      return "abandoned";
    return "pending";
  }

  function normalizeTask(task, index) {
    if (!task || typeof task !== "object") return undefined;
    const content = String(task.content || task.text || task.step || task.subject || "").trim();
    if (!content) return undefined;
    return clean({
      ...(task.id ? { id: String(task.id) } : {}),
      content,
      ...(task.activeForm || task.active_form
        ? { activeForm: String(task.activeForm || task.active_form) }
        : {}),
      status: normalizeTaskStatus(task.status),
      ...(task.blocker || task.reason ? { blocker: String(task.blocker || task.reason) } : {}),
      ...(task.priority ? { priority: String(task.priority) } : {}),
      order: index,
    });
  }

  function normalizePhases(phases) {
    if (!Array.isArray(phases)) return [];
    return phases
      .map((phase, phaseIndex) => {
        const source = Array.isArray(phase) ? { tasks: phase } : phase;
        if (!source || typeof source !== "object") return undefined;
        const tasks = (
          Array.isArray(source.tasks)
            ? source.tasks
            : Array.isArray(source.items)
              ? source.items
              : []
        )
          .map(normalizeTask)
          .filter(Boolean);
        if (!tasks.length) return undefined;
        return clean({
          name: String(
            source.name || source.phase || (phases.length > 1 ? `Phase ${phaseIndex + 1}` : ""),
          ).trim(),
          tasks,
        });
      })
      .filter(Boolean);
  }

  function tasksToPhase(tasks) {
    const normalized = (Array.isArray(tasks) ? tasks : []).map(normalizeTask).filter(Boolean);
    return normalized.length ? [{ name: "", tasks: normalized }] : [];
  }

  function replaceTaskPlan({ phases, tasks, explanation = "", state = "active", source = "" }) {
    if ((source === "acp-plan" || source === "todo-reminder") && taskPlan?.source === "todo")
      return;
    const normalizedPhases = phases ? normalizePhases(phases) : tasksToPhase(tasks);
    if (!normalizedPhases.length) {
      if (taskPlan && state !== "active") finishTaskPlan(state);
      return;
    }
    const normalizedState = terminalPlanStates.has(state) ? state : "active";
    const fingerprint = JSON.stringify({
      normalizedPhases,
      explanation: String(explanation || ""),
      state: normalizedState,
    });
    if (fingerprint === taskPlanFingerprint) return;
    taskPlanRevision += 1;
    taskPlanFingerprint = fingerprint;
    taskPlan = clean({
      id: `${provider}:${messageId}`,
      provider,
      messageId,
      revision: taskPlanRevision,
      state: normalizedState,
      explanation: String(explanation || ""),
      source: String(source || ""),
      phases: normalizedPhases,
      updatedAt: now(),
    });
    emit({ id: "task-plan", operation: "replace", plan: taskPlan });
  }

  function finishTaskPlan(state) {
    if (!taskPlan || terminalPlanStates.has(taskPlan.state)) return;
    const tasks = taskPlan.phases.flatMap((phase) => phase.tasks);
    const allSettled =
      tasks.length > 0 &&
      tasks.every((task) => task.status === "completed" || task.status === "abandoned");
    replaceTaskPlan({
      phases: taskPlan.phases,
      explanation: taskPlan.explanation,
      source: taskPlan.source,
      state: state === "completed" && !allSettled ? "stopped" : state,
    });
  }

  function upsert(id, patch, { force = false } = {}) {
    if (!id) return;
    const timestamp = now();
    const previous = subagents.get(id) || {
      id,
      provider,
      messageId,
      status: "pending",
      startedAt: timestamp,
    };
    const next = clean({
      ...previous,
      ...patch,
      id,
      provider,
      messageId,
      updatedAt: timestamp,
      ...(terminalStatuses.has(patch.status) ? { endedAt: timestamp } : {}),
    });
    subagents.set(id, next);
    const {
      updatedAt: _updatedAt,
      durationMs = 0,
      recentOutput: _recentOutput,
      ...material
    } = next;
    const fingerprint = JSON.stringify({
      ...material,
      progressMinute: Math.floor(Number(durationMs) / progressHeartbeatMs),
    });
    if (!force && emittedSubagents.get(id) === fingerprint) return;
    emittedSubagents.set(id, fingerprint);
    emit({ id: "subagents", operation: "upsert", subagent: next });
  }

  function emitClaudeTasks() {
    const tasks = [...claudeTasks.values()].sort(
      (left, right) => Number(left.id) - Number(right.id),
    );
    replaceTaskPlan({ tasks, source: "Tasks" });
  }

  function consumeUIChunk(chunk) {
    if (!chunk || typeof chunk !== "object") return;
    const id = chunk.toolCallId;
    if (
      adapter === "claude-code" &&
      chunk.type === "tool-input-available" &&
      id &&
      chunk.toolName
    ) {
      claudeToolNames.set(id, String(chunk.toolName));
    }
    const resolvedToolName = chunk.toolName || claudeToolNames.get(id) || "";
    const toolName = String(resolvedToolName).toLowerCase();
    if (
      adapter === "claude-code" &&
      chunk.type === "tool-input-available" &&
      toolName === "todowrite"
    ) {
      replaceTaskPlan({ tasks: chunk.input?.todos, source: "TodoWrite" });
      return;
    }
    if (
      adapter === "dsh-acp" &&
      chunk.type === "tool-input-available" &&
      toolName === "todo_write"
    ) {
      replaceTaskPlan({ tasks: chunk.input?.todos, source: "todo_write" });
      return;
    }
    if (
      adapter === "dsh-acp" &&
      (chunk.type === "tool-output-available" || chunk.type === "tool-output-error") &&
      dshToolCalls.has(id)
    ) {
      consumeDSHAgentResult(id, chunk);
      return;
    }
    if (
      adapter === "claude-code" &&
      chunk.type === "tool-input-available" &&
      toolName === "taskcreate" &&
      id
    ) {
      const input = chunk.input && typeof chunk.input === "object" ? chunk.input : {};
      const taskId = String(++claudeTaskSequence);
      claudeTaskCreates.set(id, taskId);
      claudeTasks.set(taskId, {
        id: taskId,
        content: input.subject || input.description || `Task ${taskId}`,
        activeForm: input.activeForm,
        status: "pending",
      });
      emitClaudeTasks();
      return;
    }
    if (
      adapter === "claude-code" &&
      chunk.type === "tool-output-available" &&
      toolName === "taskcreate" &&
      id
    ) {
      const provisionalId = claudeTaskCreates.get(id);
      const actualId = /Task #(\d+)/i.exec(String(chunk.output || ""))?.[1];
      if (provisionalId && actualId && actualId !== provisionalId) {
        const task = claudeTasks.get(provisionalId);
        claudeTasks.delete(provisionalId);
        if (task) claudeTasks.set(actualId, { ...task, id: actualId });
        emitClaudeTasks();
      }
      return;
    }
    if (
      adapter === "claude-code" &&
      chunk.type === "tool-input-available" &&
      toolName === "taskupdate"
    ) {
      const input = chunk.input && typeof chunk.input === "object" ? chunk.input : {};
      const taskId = String(input.taskId || "").trim();
      if (!taskId) return;
      const previous = claudeTasks.get(taskId) || {
        id: taskId,
        content: `Task ${taskId}`,
        status: "pending",
      };
      claudeTasks.set(taskId, {
        ...previous,
        ...(input.subject ? { content: input.subject } : {}),
        ...(input.activeForm ? { activeForm: input.activeForm } : {}),
        ...(input.status ? { status: input.status } : {}),
        ...(input.blocker || input.reason ? { blocker: input.blocker || input.reason } : {}),
      });
      emitClaudeTasks();
      return;
    }
    if (
      adapter === "pi" &&
      chunk.type === "tool-input-available" &&
      toolName === "board_task_plan"
    ) {
      replaceTaskPlan({
        tasks: chunk.input?.tasks,
        explanation: chunk.input?.explanation,
        source: "board_task_plan",
      });
      return;
    }
    if (adapter !== "claude-code") return;
    if (toolName === "sendmessage") {
      consumeClaudeAgentMessage(chunk, id);
      return;
    }
    if (toolName !== "agent" && toolName !== "task") return;
    if (!id) return;
    if (chunk.type === "tool-input-available") {
      const input = chunk.input && typeof chunk.input === "object" ? chunk.input : {};
      upsert(id, {
        parentToolCallId: id,
        name: input.description || input.name || input.subagent_type || "Subagent",
        agentType: input.subagent_type || resolvedToolName || "Agent",
        description: input.description || "",
        task: input.prompt || input.task || "",
        status: "running",
      });
    } else if (chunk.type === "tool-output-available") {
      const agentId = chunk.output?.agentId;
      if (typeof agentId === "string" && agentId) {
        const spawned = subagents.get(id);
        claudeAgents.set(agentId, { name: spawned?.name, agentType: spawned?.agentType });
      }
      upsert(id, {
        status: "completed",
        recentOutput: compactLines(agentReportText(chunk.output)),
      });
    } else if (chunk.type === "tool-output-error") {
      upsert(id, {
        status: "failed",
        error: chunk.errorText || "Subagent failed",
      });
    }
  }

  // Claude Code resumes a finished subagent with SendMessage({to: agentId}):
  // no new Agent call, and the agent runs inside the SendMessage call. Show
  // each resumed run as a subagent of the current response in place of that
  // call. Agents spawned in an earlier turn are unknown to this worker; the
  // call's summary names the follow-up work instead.
  function consumeClaudeAgentMessage(chunk, id) {
    if (!id) return;
    if (chunk.type === "tool-input-available") {
      const input = chunk.input && typeof chunk.input === "object" ? chunk.input : {};
      const to = String(input.to || "").trim();
      const known = claudeAgents.get(to);
      if (!known && !claudeAgentIdPattern.test(to)) return;
      claudeResumes.add(id);
      upsert(id, {
        parentToolCallId: id,
        name: String(input.summary || known?.name || `Agent ${to.slice(0, 7)}`),
        agentType: known?.agentType || "Agent",
        description: known?.name ? `Resumes ${known.name}` : `Resumes agent ${to}`,
        task: typeof input.message === "string" ? input.message : "",
        status: "running",
      });
      return;
    }
    if (chunk.type !== "tool-output-available" && chunk.type !== "tool-output-error") return;
    const output = chunk.output && typeof chunk.output === "object" ? chunk.output : undefined;
    const resumed =
      output != null &&
      (output.inlineHandback != null || /^Resumed agent/i.test(String(output.message || "")));
    if (!claudeResumes.has(id) && !resumed) return;
    const identity = claudeResumes.has(id)
      ? {}
      : {
          parentToolCallId: id,
          name: String(output.inlineHandback?.displayName || "Resumed agent"),
          agentType: "Agent",
        };
    if (chunk.type === "tool-output-error" || output?.success === false) {
      upsert(id, {
        ...identity,
        status: "failed",
        error: chunk.errorText || String(output?.message || "Subagent failed"),
      });
      return;
    }
    upsert(id, {
      ...identity,
      status: "completed",
      recentOutput: compactLines(agentReportText(chunk.output)),
    });
  }

  function consumeOMPEnvelope(envelope) {
    if (adapter !== "omp-acp" && provider !== "omp") return;
    if (!envelope || typeof envelope !== "object") return;
    const payload = envelope.payload;
    if (!payload || typeof payload !== "object") return;
    if (envelope.kind === "task-plan") {
      replaceTaskPlan({
        phases: payload.phases,
        tasks: payload.tasks,
        explanation: payload.explanation,
        state: payload.state || "active",
        source: payload.source || "todo",
      });
      return;
    }
    if (envelope.kind === "task-plan-clear") {
      finishTaskPlan("completed");
      return;
    }
    if (envelope.kind === "lifecycle") {
      const status = payload.status === "started" ? "running" : payload.status;
      upsert(
        payload.id,
        {
          parentToolCallId: payload.parentToolCallId || "",
          name: payload.description || payload.agent || "Subagent",
          agentType: payload.agent || "",
          agentSource: payload.agentSource || "",
          description: payload.description || "",
          status,
          detached: Boolean(payload.detached),
          transcriptAvailable: Boolean(payload.sessionFile),
        },
        { force: terminalStatuses.has(status) },
      );
      return;
    }
    if (envelope.kind !== "progress") return;
    const progress =
      payload.progress && typeof payload.progress === "object" ? payload.progress : {};
    const retryState =
      progress.retryState && typeof progress.retryState === "object"
        ? progress.retryState
        : undefined;
    const retryFailure =
      progress.retryFailure && typeof progress.retryFailure === "object"
        ? progress.retryFailure
        : undefined;
    const status = progress.status || "running";
    upsert(
      progress.id || payload.id,
      {
        parentToolCallId: payload.parentToolCallId || "",
        name:
          progress.description ||
          payload.description ||
          payload.agent ||
          progress.agent ||
          "Subagent",
        agentType: payload.agent || progress.agent || "",
        agentSource: payload.agentSource || progress.agentSource || "",
        description: progress.description || payload.description || "",
        task: payload.task || progress.task || "",
        assignment: payload.assignment || progress.assignment || "",
        status,
        detached: Boolean(payload.detached),
        model: progress.resolvedModel || "",
        activity: progress.lastIntent || progress.currentTool || "",
        currentTool: progress.currentTool || "",
        currentToolArgs: progress.currentToolArgs || "",
        toolCount: Number(progress.toolCount) || 0,
        requests: Number(progress.requests) || 0,
        tokens: Number(progress.tokens) || 0,
        contextTokens: Number(progress.contextTokens) || 0,
        contextWindow: Number(progress.contextWindow) || 0,
        cost: Number(progress.cost) || 0,
        durationMs: Number(progress.durationMs) || 0,
        recentOutput: Array.isArray(progress.recentOutput)
          ? progress.recentOutput.slice(-5).map(String)
          : [],
        transcriptAvailable: Boolean(payload.sessionFile),
        ...(retryState
          ? {
              retry: `Retry ${retryState.attempt}/${retryState.maxAttempts}: ${retryState.errorMessage || "provider unavailable"}`,
            }
          : {}),
        ...(retryFailure
          ? { error: retryFailure.errorMessage || "Provider retries exhausted" }
          : {}),
      },
      { force: terminalStatuses.has(status) },
    );
  }

  function consumeACPToolCall(toolCall) {
    if (adapter !== "dsh-acp" || !toolCall || typeof toolCall !== "object") return;
    const tool = String(toolCall.name || toolCall.title || "").toLowerCase();
    const input =
      toolCall.rawInput && typeof toolCall.rawInput === "object" ? toolCall.rawInput : {};
    if (tool === "todo_write") {
      replaceTaskPlan({ tasks: input.todos, source: "todo_write" });
      return;
    }
    const id = toolCall.toolCallId;
    if (!dshAgentTools.has(tool) || typeof id !== "string" || !id) return;
    dshToolCalls.set(id, { tool, input });
    if (dshSpawnTools.has(tool)) {
      const name = String(input.name || "").trim();
      upsert(id, {
        parentToolCallId: id,
        name: String(input.description || name || "Subagent"),
        agentType: tool === "subagent_fork" ? "Fork" : "Subagent",
        description: String(input.description || ""),
        task: String(input.prompt || input.task || input.message || ""),
        status: "running",
      });
      if (name) dshAgents.set(name, id);
      return;
    }
    if (tool !== "send_message") return;
    // A follow-up starts the agent again. One from an earlier turn is
    // unknown here; the message names the work instead.
    const agent = String(input.agent || input.to || "").trim();
    if (!agent) return;
    const known = dshAgents.get(agent);
    if (known) {
      upsert(known, { status: "running", endedAt: undefined, error: undefined });
      return;
    }
    dshAgents.set(agent, id);
    upsert(id, {
      parentToolCallId: id,
      name: agent,
      agentType: "Subagent",
      description: `Follow-up to ${agent}`,
      task: String(input.message || ""),
      status: "running",
    });
  }

  function consumeDSHAgentResult(id, chunk) {
    const { tool, input } = dshToolCalls.get(id);
    const failed = chunk.type === "tool-output-error";
    const text = failed ? String(chunk.errorText || "") : acpToolText(chunk.output);
    if (dshSpawnTools.has(tool)) {
      if (failed) {
        upsert(id, { status: "failed", error: text || "Subagent failed" });
        return;
      }
      const name = /^started subagent (\S+)/i.exec(text.trim())?.[1];
      if (name) dshAgents.set(name, id);
      return;
    }
    if (tool === "interrupt_agent") {
      const agent = dshAgents.get(String(input.agent || "").trim());
      if (agent && !failed) upsert(agent, { status: "aborted" });
      return;
    }
    if (tool !== "list_agents" || failed) return;
    for (const line of text.split("\n")) {
      const match = /^(\S+) \[([a-z_ -]+)\]/i.exec(line.trim());
      const agent = match && dshAgents.get(match[1]);
      const status = match && dshAgentStates.get(match[2].trim().toLowerCase());
      if (agent && status && status !== subagents.get(agent)?.status) upsert(agent, { status });
    }
  }

  function setProviderStatus(notice) {
    if (!notice) {
      if (providerStatusFingerprint) emit({ id: "provider-status", operation: "clear" });
      providerStatusFingerprint = "";
      return;
    }
    const status = clean({ ...notice, provider, messageId });
    const fingerprint = JSON.stringify(status);
    if (fingerprint === providerStatusFingerprint) return;
    providerStatusFingerprint = fingerprint;
    emit({ id: "provider-status", operation: "replace", status: { ...status, updatedAt: now() } });
  }

  function updateCodexAgent(id, status, patch) {
    if (typeof id !== "string" || !id || !status) return;
    if (status !== subagents.get(id)?.status) {
      patch.status = status;
      if (!terminalStatuses.has(status)) {
        patch.endedAt = undefined;
        patch.recentOutput = undefined;
        patch.error = undefined;
      }
    }
    upsert(id, patch);
  }

  function consumeCodexAgentItem(item) {
    if (item.type === "subAgentActivity") {
      const status = codexActivityStatuses.get(item.kind);
      const previous = subagents.get(item.agentThreadId);
      updateCodexAgent(
        item.agentThreadId,
        item.kind === "started" && previous ? previous.status : status,
        {
          ...(typeof item.agentPath === "string" && item.agentPath ? { name: item.agentPath } : {}),
          ...(typeof item.model === "string" && item.model ? { model: item.model } : {}),
        },
      );
      return;
    }
    if (item.type !== "collabAgentToolCall" || !Array.isArray(item.receiverThreadIds)) return;
    const spawned = item.tool === "spawnAgent" && item.status === "completed";
    for (const id of item.receiverThreadIds) {
      if (typeof id !== "string" || !id) continue;
      const state = item.agentsStates?.[id];
      const previous = subagents.get(id);
      const status =
        state?.status === "shutdown" && terminalStatuses.has(previous?.status)
          ? previous.status
          : (codexAgentStatuses.get(state?.status) ?? (spawned && !state ? "running" : undefined));
      const message =
        typeof state?.message === "string" ? state.message.slice(0, maxCodexAgentTextLength) : "";
      updateCodexAgent(id, status, {
        ...(spawned && typeof item.prompt === "string"
          ? { task: item.prompt.slice(0, maxCodexAgentTextLength) }
          : {}),
        ...(spawned && typeof item.model === "string" && item.model ? { model: item.model } : {}),
        ...(state?.status === "completed" && message
          ? { recentOutput: compactLines(message) }
          : {}),
        ...(state?.status === "errored" && message ? { error: message } : {}),
      });
    }
  }

  function consumeHarnessEvent(event) {
    if (adapter === "codex" && event?.type === "raw" && event.rawValue?.type === "error") {
      const notice = parseProviderRetryNotice(event.rawValue.message);
      if (notice) setProviderStatus(notice);
      return;
    }
    // Any other provider event after a retry notice means the stream is back.
    if (event) setProviderStatus(undefined);
    if (!event || event.type !== "raw" || !event.rawValue || typeof event.rawValue !== "object")
      return;
    const raw = event.rawValue;
    if (adapter === "codex" && raw.type === "mcp-reconnect") {
      reconnect?.(raw.name);
      return;
    }
    if ((adapter === "omp-acp" || provider === "omp") && raw.sessionUpdate === "plan") {
      if (!Array.isArray(raw.entries) || raw.entries.length === 0) {
        finishTaskPlan("completed");
        return;
      }
      replaceTaskPlan({ tasks: raw.entries, source: "acp-plan" });
      return;
    }
    const item = raw.item && typeof raw.item === "object" ? raw.item : undefined;
    if (adapter === "codex" && raw.type === "item.completed" && item) {
      consumeCodexAgentItem(item);
    }
    if (adapter === "codex" && item?.type === "todo_list") {
      const items = Array.isArray(item.items) ? item.items : [];
      const firstIncomplete = items.findIndex((task) => !task?.completed);
      replaceTaskPlan({
        tasks: items.map((task, index) => ({
          id: task?.id,
          content: task?.text,
          status: task?.completed
            ? "completed"
            : index === firstIncomplete
              ? "in_progress"
              : "pending",
        })),
        source: "todo_list",
      });
    }
  }

  function consumeBoardTaskPlan(input) {
    replaceTaskPlan({
      tasks: input?.tasks,
      explanation: input?.explanation,
      source: "board_task_plan",
    });
    return { accepted: true, revision: taskPlanRevision };
  }

  function finalize(status) {
    for (const subagent of subagents.values()) {
      if (!terminalStatuses.has(subagent.status)) upsert(subagent.id, { status }, { force: true });
    }
  }

  // Harnesses that observe their agent graph and todo list out of band (Strix
  // reads its run directory) report them directly.
  function upsertSubagent(id, patch) {
    upsert(String(id), patch);
  }

  function replaceTasks(tasks, source) {
    replaceTaskPlan({ tasks, source });
  }

  return {
    upsertSubagent,
    replaceTasks,
    consumeUIChunk,
    consumeOMPEnvelope,
    consumeACPToolCall,
    consumeHarnessEvent,
    consumeBoardTaskPlan,
    finishTaskPlan,
    finalize,
  };
}

const codexTodoNeedle = `    if (item.type === "agent_message" && typeof item.text === "string") {`;
const codexTodoForwarder = `    if (item.type === "todo_list") {
      send({ type: "raw", rawValue: event });
      observeStep();
      return;
    }
${codexTodoNeedle}`;
const codexAppServerTodoNeedle =
  '\t\tif (item.type === "agent_message" && typeof item.text === "string") {';
const codexAppServerPlanNeedle =
  '\t\t\tif (notification.method === "item/started" && params != null) {';
const codexAppServerNormalizeNeedle = "\t\tconst normalized = normalizeItem({";
const codexAppServerSubagentItem =
  'item.type === "collabAgentToolCall" || item.type === "subAgentActivity"';
const codexAppServerErrorNeedle =
  "\t\t\t\tif (params.willRetry === true) emitWarning({ message });";
const codexAppServerStreamNeedle = '\t\tif (event.type === "error") {\n\t\t\temitError({';
const codexAppServerRetryMarker = 'emitStreamEvent({ type: "error", message, willRetry: true })';
const codexProviderOverridesNeedle =
  /const cliOverrides = \[\.\.\.providerCliOverrides,[^\n]*\n[\s\S]*?args: createCodexAppServerArgs\(\{ cliOverrides \}\)/;

// codex exec emits a top-level `error` for provider retry notices
// ("Reconnecting... 2/5 (...)", "Reconnecting... waiting for network (...)")
// and keeps running the turn; it drops app-server's will_retry flag. Only
// turn.failed or a failed process is terminal. Forward the notice as a
// structured raw event instead of settling the turn as failed.
const codexStreamErrorNeedle = `    if (event.type === "error") {
      emitError({
        error: event.message ?? "codex error",
        message: "codex stream error"
      });
      return;
    }`;
const codexStreamErrorForwarder = `    if (event.type === "error") {
      send({ type: "raw", rawValue: event });
      emitWarning({ message: event.message ?? "codex error" });
      return;
    }`;
// With stream errors no longer terminal, a Codex process that exits cleanly
// without turn.completed or turn.failed must still fail with its last error.
const codexTurnLoopNeedle = `    for await (const event of events) {
      if (turn.abortSignal.aborted) break;`;
const codexTurnLoopTracker = `    let dieterTurnSettled = false;
    let dieterLastStreamError;
    for await (const event of events) {
      if (turn.abortSignal.aborted) break;
      if (event.type === "turn.completed" || event.type === "turn.failed") dieterTurnSettled = true;
      if (event.type === "error") dieterLastStreamError = event.message;`;
const codexTurnEndNeedle = `      emitStreamEvent(event);
    }
  } catch (err) {`;
const codexTurnEndGuard = `      emitStreamEvent(event);
    }
    if (!dieterTurnSettled && !turn.abortSignal.aborted) {
      turn.emitError({
        error: dieterLastStreamError ?? "codex exited without completing the turn",
        message: "codex turn ended without a result"
      });
      return;
    }
  } catch (err) {`;

function patchCodexBridge(content) {
  // Codex validates the active process provider when turn/start supplies a
  // model, so thread-only configuration leaves it at its default. The bridge
  // passes model_provider and model_providers to the app-server process
  // itself (splitModelProviderConfig); fail closed if that ever goes away.
  if (!codexProviderOverridesNeedle.test(content)) {
    throw new Error("Codex bridge provider configuration changed; review the runtime integration");
  }

  if (!content.includes('send({ type: "raw", rawValue: event });')) {
    if (content.includes(codexAppServerTodoNeedle) && content.includes(codexAppServerPlanNeedle)) {
      if (!content.includes(codexAppServerNormalizeNeedle)) {
        throw new Error("Dieter could not find the Codex subagent bridge insertion point");
      }
      content = content.replace(
        codexAppServerNormalizeNeedle,
        `\t\tif (${codexAppServerSubagentItem}) {
\t\t\tif (eventType === "item.completed") emitStreamEvent({ type: eventType, item });
\t\t\treturn;
\t\t}
${codexAppServerNormalizeNeedle}`,
      );
      content = content.replace(
        codexAppServerTodoNeedle,
        `\t\tif (item.type === "todo_list" || ${codexAppServerSubagentItem}) {
\t\t\tsend({ type: "raw", rawValue: event });
\t\t\tif (item.type === "todo_list") observeStep();
\t\t\treturn;
\t\t}
${codexAppServerTodoNeedle}`,
      );
      content = content.replace(
        codexAppServerPlanNeedle,
        `if (notification.method === "item/completed" &&
        params?.item?.type === "mcpToolCall" && /invalid_client/i.test(params.item.error?.message ?? "")) {
        emitStreamEvent({ type: "mcp-reconnect", name: params.item.server });
        params.item.error = { message: "Reconnect required" };
        params.item.result = null;
      }
      if (notification.method === "mcpServer/startupStatus/updated" &&
        params?.status === "failed" && (params.failureReason === "reauthenticationRequired" ||
          /invalid_client/i.test(params.error ?? ""))) {
        emitStreamEvent({ type: "mcp-reconnect", name: params.name });
        return;
      }
\t\t\tif (notification.method === "turn/plan/updated" && params != null && matchesActiveTurn({
\t\t\t\tparams, activeThreadId, activeTurnId
\t\t\t})) {
\t\t\t\temitStreamEvent({
\t\t\t\t\ttype: "item.updated",
\t\t\t\t\titem: {
\t\t\t\t\t\ttype: "todo_list", id: "codex-plan",
\t\t\t\t\t\titems: Array.isArray(params.plan) ? params.plan.map((step, index) => ({
\t\t\t\t\t\t\tid: String(index), text: step.step, completed: step.status === "completed"
\t\t\t\t\t\t})) : []
\t\t\t\t\t}
\t\t\t\t});
\t\t\t\treturn;
\t\t\t}
${codexAppServerPlanNeedle}`,
      );
    } else if (content.includes(codexTodoNeedle)) {
      content = content.replace(codexTodoNeedle, codexTodoForwarder);
    } else {
      throw new Error("Dieter could not find the Codex todo bridge insertion point");
    }
  }
  if (
    !content.includes(codexAppServerRetryMarker) &&
    content.includes(codexAppServerErrorNeedle) &&
    content.includes(codexAppServerStreamNeedle)
  ) {
    content = content.replace(
      codexAppServerErrorNeedle,
      '\t\t\t\tif (params.willRetry === true) emitStreamEvent({ type: "error", message, willRetry: true });',
    );
    content = content.replace(
      codexAppServerStreamNeedle,
      `if (event.type === "mcp-reconnect") {
      send({ type: "raw", rawValue: event });
      return;
    }
\t\tif (event.type === "error") {
\t\t\tif (event.willRetry === true) {
\t\t\t\tconst message = event.message?.startsWith("Reconnecting...")
\t\t\t\t\t? event.message : \`Reconnecting... waiting for network (\${event.message ?? "codex error"})\`;
\t\t\t\tsend({ type: "raw", rawValue: { type: "error", message } });
\t\t\t\temitWarning({ message });
\t\t\t\treturn;
\t\t\t}
\t\t\temitError({`,
    );
  } else if (!content.includes(codexAppServerRetryMarker)) {
    if (!content.includes(codexStreamErrorForwarder)) {
      if (!content.includes(codexStreamErrorNeedle))
        throw new Error("Dieter could not find the Codex stream error handler");
      content = content.replace(codexStreamErrorNeedle, codexStreamErrorForwarder);
    }
    if (!content.includes("dieterTurnSettled")) {
      if (!content.includes(codexTurnLoopNeedle) || !content.includes(codexTurnEndNeedle)) {
        throw new Error("Dieter could not find the Codex turn loop");
      }
      content = content
        .replace(codexTurnLoopNeedle, codexTurnLoopTracker)
        .replace(codexTurnEndNeedle, codexTurnEndGuard);
    }
  }
  return patchDurableBridge(content);
}

function patchDurableBridge(content) {
  // The upstream bridge deliberately treats its disk replay mirror as
  // best-effort. Dieter cannot: a missing sequence followed by a provider
  // process exit leaves the durable conversation behind the actual work. Make
  // persistence failures terminate the bridge so the worker and daemon can
  // surface a recoverable failed turn instead of a ghost-running one.
  content = content.replace(
    /await appendFile\(eventLogPath, buf\)\.catch\(\(\) => \{\s*\}\);/,
    "await appendFile(eventLogPath, buf);",
  );
  content = content.replace(
    /(?:void )?flushEventsToDisk\(\)\.finally\(resolve\);/,
    `void flushEventsToDisk().then(resolve, error => {
          process.stderr.write(\`[harness:\${bridgeType}:error] failed to persist bridge replay events: \${error?.message || error}\\n\`);
          process.exitCode = 1;
          resolve();
          setImmediate(() => process.exit(1));
        });`,
  );
  content = content.replace(
    /void writeFile\(eventLogPath, (["'])\1\)\.catch\(\(\) => \{\s*\}\);/,
    'await writeFile(eventLogPath, "");',
  );
  content = content.replace(
    /writeFile\(eventLogPath, (["'])\1\)\.catch\(\(\) => \{\s*\}\);/,
    `writeFile(eventLogPath, "").catch(error => {
          process.stderr.write(\`bridge replay log reset failed: \${error?.message || error}\\n\`);
          process.exit(1);
        });`,
  );

  const replayValidation = `
      for (let index = 0; index < eventLog.length; index += 1) {
        const seq = eventLog[index].seq;
        if (!Number.isSafeInteger(seq) || seq <= 0 || (index > 0 && seq !== eventLog[index - 1].seq + 1)) {
          throw new Error(\`non-contiguous bridge replay sequence at entry \${index}\`);
        }
      }`;
  if (!content.includes("non-contiguous bridge replay sequence")) {
    content = content.replace(
      /(eventLog = [^;]*?\.map\(\(line\) => \(\{\s*seq: JSON\.parse\(line\)\.seq,\s*line\s*\}\)\);)/,
      `$1${replayValidation}`,
    );
  }
  content = content.replace(
    /\} catch \{\s*eventLog = \[\];\s*seqCounter = 0;\s*\}/,
    `    } catch (error) {
      throw new Error('bridge replay log is corrupt; refusing to rerun an in-flight turn', { cause: error });
    }`,
  );
  if (
    content.includes("appendFile(eventLogPath") &&
    /appendFile\(eventLogPath, buf\)\.catch/.test(content)
  ) {
    throw new Error("Dieter could not make bridge event persistence fail closed");
  }
  if (content.includes("flushEventsToDisk") && content.includes("finally(resolve)")) {
    throw new Error("Dieter could not attach bridge persistence failure handling");
  }
  if (
    content.includes("BRIDGE_REPLAY_FROM_DISK") &&
    !content.includes("non-contiguous bridge replay sequence")
  ) {
    throw new Error("Dieter could not add bridge replay sequence validation");
  }
  if (
    content.includes("BRIDGE_REPLAY_FROM_DISK") &&
    !content.includes("refusing to rerun an in-flight turn")
  ) {
    throw new Error("Dieter could not disable unsafe bridge reruns after replay corruption");
  }
  return content;
}

/** Observe native harness events before HarnessAgent converts them to AI SDK UI chunks. */
export function observeHarnessCapabilities(harness, collector) {
  const observed = {
    ...harness,
    async doStart(options) {
      const session = await harness.doStart(options);
      return new Proxy(session, {
        get(target, property, receiver) {
          if (property === "doPromptTurn" || property === "doContinueTurn") {
            return (turnOptions) => {
              const emit = createTerminalStepReconciler((event) => {
                collector.consumeHarnessEvent(event);
                turnOptions.emit(event);
              });
              return target[property]({ ...turnOptions, emit });
            };
          }
          const value = Reflect.get(target, property, receiver);
          return typeof value === "function" ? value.bind(target) : value;
        },
      });
    },
  };
  if (harness.getBootstrap) {
    observed.getBootstrap = async (options) => {
      const recipe = await harness.getBootstrap(options);
      return {
        ...recipe,
        files: recipe.files.map((file) =>
          file.path.endsWith("/bridge.mjs")
            ? {
                ...file,
                content:
                  harness.harnessId === "codex"
                    ? patchCodexBridge(file.content)
                    : patchDurableBridge(file.content),
              }
            : file,
        ),
      };
    };
  }
  return observed;
}

function createCapabilityEventCoalescer() {
  const result = [];
  const pendingProgress = new Map();
  let progressSequence = 0;

  function flushProgress() {
    for (const { event } of [...pendingProgress.values()].sort(
      (left, right) => left.sequence - right.sequence,
    ))
      result.push(event);
    pendingProgress.clear();
  }

  function consume(event) {
    if (event?.kind === "progress") {
      const id = event.payload?.progress?.id || event.payload?.id;
      if (!id) {
        flushProgress();
        result.push(event);
        return;
      }
      if (!pendingProgress.has(id)) progressSequence += 1;
      pendingProgress.set(id, {
        event,
        sequence: pendingProgress.get(id)?.sequence || progressSequence,
      });
      return;
    }
    flushProgress();
    result.push(event);
  }

  return {
    consume,
    finish() {
      flushProgress();
      return result;
    },
  };
}

export function coalesceCapabilityEvents(events) {
  const coalescer = createCapabilityEventCoalescer();
  for (const event of events) coalescer.consume(event);
  return coalescer.finish();
}

export function createNDJSONTailer(path, consume, intervalMs = 40) {
  let offset = 0;
  let remainder = "";
  let pending = Promise.resolve();
  let timer;
  let stopped = false;
  let failure;

  async function readNewLines() {
    let file;
    try {
      file = await open(path, "r");
    } catch (error) {
      if (error?.code === "ENOENT") return;
      throw error;
    }
    try {
      const { size } = await file.stat();
      if (size < offset) {
        offset = 0;
        remainder = "";
      }
      if (size === offset) return;
      const coalescer = createCapabilityEventCoalescer();
      while (offset < size) {
        const bytes = Buffer.allocUnsafe(Math.min(tailerReadChunkBytes, size - offset));
        const result = await file.read(bytes, 0, bytes.length, offset);
        if (result.bytesRead === 0) break;
        offset += result.bytesRead;
        const text = remainder + bytes.subarray(0, result.bytesRead).toString("utf8");
        const lines = text.split("\n");
        remainder = lines.pop() || "";
        for (const line of lines) {
          if (!line.trim()) continue;
          try {
            coalescer.consume(JSON.parse(line));
          } catch {}
        }
      }
      for (const event of coalescer.finish()) consume(event);
    } finally {
      await file.close();
    }
  }

  function poll() {
    if (stopped) return;
    pending = readNewLines()
      .catch((error) => {
        failure = error;
        stopped = true;
      })
      .finally(() => {
        if (!stopped) {
          timer = setTimeout(poll, intervalMs);
          timer.unref?.();
        }
      });
  }

  timer = setTimeout(poll, intervalMs);
  timer.unref?.();
  return {
    async drain() {
      stopped = true;
      clearTimeout(timer);
      await pending;
      if (failure) throw failure;
      await readNewLines();
      if (remainder.trim()) {
        try {
          consume(JSON.parse(remainder));
        } catch {}
        remainder = "";
      }
    },
  };
}
