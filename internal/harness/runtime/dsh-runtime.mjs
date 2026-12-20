import { readFileSync } from "node:fs";
import { createACP } from "./acp-runtime.mjs";
import { dshACPArgs, dshPackageVersion } from "./provider-options.mjs";

// The ACP bridge starts this proxy instead of `dsh`; see dsh-acp-proxy.mjs.
export const dshProxyExecutable = "dieter-dsh-acp";
// The turn's reasoning effort, read by the proxy.
export const dshEffortVariable = "DIETER_DSH_REASONING_EFFORT";
// The user's home directory, which the proxy restores for DSH.
export const dshUserHomeVariable = "DIETER_DSH_USER_HOME";

const proxySource = readFileSync(new URL("./dsh-acp-proxy.mjs", import.meta.url), "utf8");

export function dshSource() {
  return { type: "npm-simple", packageName: "@deepseek-ai/dsh", packageVersion: dshPackageVersion };
}

// The bridge installs the pinned DSH with npm into its private home. The
// proxy goes next to it, so turns and discovery share one bootstrap recipe.
export function withDSHProxy(recipe) {
  const bin = "home/.local/bin";
  return {
    ...recipe,
    files: [
      ...recipe.files,
      { path: `${recipe.bootstrapDir}/${dshProxyExecutable}.mjs`, content: proxySource },
    ],
    commands: [
      ...recipe.commands,
      {
        command: `mkdir -p ${bin} && cp ${dshProxyExecutable}.mjs ${bin}/${dshProxyExecutable} && chmod 755 ${bin}/${dshProxyExecutable}`,
      },
    ],
  };
}

export function createLocalDSH(settings = {}) {
  const harness = createACP({
    harnessId: "dsh",
    source: dshSource(),
    executable: dshProxyExecutable,
    args: dshACPArgs(),
    // DSH owns its provider catalog. Dieter's discovered RuntimeModel is the
    // opaque value DSH advertised for this standard ACP option.
    modelMapping: { type: "session-config-option", path: "model" },
    ...settings,
  });
  return {
    ...harness,
    async getBootstrap(options) {
      return withDSHProxy(await harness.getBootstrap(options));
    },
  };
}

// DSH reports how full a session's context is with ACP usage_update
// notifications ({used, size} in tokens), which reach the runner as raw parts.
export function dshContextUsage(part) {
  if (part?.type !== "raw") return undefined;
  const update = part.rawValue;
  if (update?.sessionUpdate !== "usage_update") return undefined;
  const usedTokens = Number(update.used);
  const windowTokens = Number(update.size);
  if (!Number.isSafeInteger(usedTokens) || usedTokens <= 0) return undefined;
  return {
    usedTokens,
    windowTokens: Number.isSafeInteger(windowTokens) && windowTokens > 0 ? windowTokens : 0,
  };
}
