// Shared vitest atoms, single-sourced so the layer configs don't copy-paste
// them. Each layer mergeConfig's its own include/timeouts on top.
const CDN_URL = "http://localhost:3000"

// data.ts/base.ts read SRR_CDN_URL at build time; every layer that loads the
// real data layer needs this define. SRR_VERSION rides along (config.ts's
// version label) with a fixed test value.
export const cdnDefine = { SRR_CDN_URL: JSON.stringify(CDN_URL), SRR_VERSION: JSON.stringify("test") }
