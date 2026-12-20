import { readFileSync } from "node:fs";
import { createACP } from "./acp-runtime.mjs";
import { dshACPArgs, dshPackageVersion } from "./provider-options.mjs";

// The ACP bridge starts this proxy instead of `dsh`; see dsh-acp-proxy.mjs.
export const dshProxyExecutable = "dieter-dsh-acp";
// The turn's reasoning effort, read by the proxy.
export const dshEffortVariable = "DIETER_DSH_REASONING_EFFORT";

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
