import { createCodex } from "@ai-sdk/harness-codex";
import { runtimeLinkedBootstrap } from "./runtime-packages.mjs";

const bridgeReasoningEfforts = new Set(["low", "medium", "high", "xhigh", "max"]);

// The adapter's bridge pins its own older CLI and installs it with a package
// manager. Link the CLI Dieter's runtime ships (package-lock.json) instead and
// keep the adapter's transport, session resume, tools, and bridge unchanged.
export function createLocalCodex(settings = {}) {
  // The bridge accepts a fixed set of efforts. Pass newer Codex modes such as
  // ultra and persistent through the thread config instead.
  const effort = settings.reasoningEffort;
  const harness = createCodex(
    effort && !bridgeReasoningEfforts.has(effort)
      ? {
          ...settings,
          reasoningEffort: undefined,
          codexConfig: { ...settings.codexConfig, model_reasoning_effort: effort },
        }
      : settings,
  );
  return {
    ...harness,
    async getBootstrap(options) {
      return runtimeLinkedBootstrap(await harness.getBootstrap(options), {
        agent: "codex",
        requires: ["@openai/codex"],
      });
    },
  };
}
