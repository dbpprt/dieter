function validUsage(value) {
  return value && typeof value === "object" ? value : undefined;
}

/**
 * Keep `usage` aligned with the most recent model request so clients can show
 * current context pressure while a multi-step turn is still running. The SDK's
 * final `totalUsage` is cumulative and remains available separately.
 *
 * `contextUsage` reports how full the context is when the harness says so
 * itself (DSH): its used tokens become the step's total and its window the
 * context window.
 */
export function createMessageMetadataTracker({
  createdAt,
  contextWindowTokens,
  contextUsage,
  reportModelId = false,
}) {
  let currentUsage;
  let modelId;

  const metadata = (fallbackUsage) => {
    const context = contextUsage?.();
    const stepUsage = currentUsage || fallbackUsage;
    const usage = context ? { ...stepUsage, totalTokens: context.usedTokens } : stepUsage;
    const windowTokens = context?.windowTokens || contextWindowTokens;
    return {
      createdAt,
      ...(usage ? { usage } : {}),
      ...(windowTokens ? { contextWindowTokens: windowTokens } : {}),
      ...(modelId ? { modelId } : {}),
    };
  };

  return ({ part }) => {
    if (part.type === "start") return { createdAt };
    if (part.type === "finish-step") {
      currentUsage = validUsage(part.usage) || currentUsage;
      // Claude's bridge reports the selected model in its init event, which
      // the harness carries through the finished step's response. An alias
      // (opus/sonnet) is not evidence of a particular model version.
      const reported = part.response?.modelId;
      if (reportModelId && typeof reported === "string") {
        modelId = /^claude-[a-z0-9-]+-\d+(?:-\d+)+$/.test(reported) ? reported : undefined;
      }
      return currentUsage || modelId || contextUsage?.() ? metadata() : undefined;
    }
    if (part.type === "finish") {
      const totalUsage = validUsage(part.totalUsage);
      return {
        ...metadata(totalUsage),
        ...(totalUsage ? { totalUsage } : {}),
      };
    }
    return undefined;
  };
}
