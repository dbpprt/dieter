// Prompt-less Claude Code session (like Dieter's usage probe): prints the
// account's supportedModels() without any credential material.
//   node claude-models.mjs <path to claude-agent-sdk/sdk.mjs>
const { query } = await import(process.argv[2]);
let release;
const idle = new Promise((r) => (release = r));
async function* noPrompt() {
  await idle;
}
const session = query({
  prompt: noPrompt(),
  options: { cwd: process.cwd(), settingSources: [], persistSession: false },
});
const timer = setTimeout(() => {
  console.error("timeout");
  process.exit(1);
}, 30000);
try {
  const info = await session.accountInfo();
  const models = await session.supportedModels();
  console.log(
    JSON.stringify(
      {
        plan: info?.subscriptionType,
        models: models.map((m) => ({
          value: m.value,
          resolved: m.resolvedModel,
          name: m.displayName,
          description: m.description,
          efforts: m.supportedEffortLevels,
          fast: m.supportsFastMode,
        })),
      },
      null,
      1,
    ),
  );
} finally {
  clearTimeout(timer);
  release();
  session.close?.();
}
