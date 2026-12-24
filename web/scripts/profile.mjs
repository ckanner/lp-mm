import assert from "node:assert/strict";

// The module that opens the real session. A sample build must not contain it.
const network = {
  "apps/platform": [
    "packages/session/src/AccessGate.tsx",
    /^packages\/session\/src\/(?:AccessGate|http|identity)\./,
  ],
  "apps/ops": [
    "packages/session/src/AccessGate.tsx",
    /^packages\/session\/src\/(?:AccessGate|http|identity)\./,
  ],
  "apps/wallet": ["packages/wallet/src/gateway.ts", /^packages\/wallet\/src\/gateway\./],
};

export function verifyProfile(members, root, demo) {
  const [gate, online] = network[root];
  assert(members.has(`${root}/src/${demo ? "main" : "live"}.tsx`), "入口未打包");
  for (const member of members) {
    if (member.startsWith(`${root}/src/`)) {
      const live = member === `${root}/src/live.tsx` || member.startsWith(`${root}/src/live/`);
      assert(live !== demo, `运行入口与离线样例混用 ${member}`);
    }
    if (demo) assert(!online.test(member), `离线包引入会话网络 ${member}`);
  }
  if (!demo) assert(members.has(gate), "生产入口须经过身份校验");
}
