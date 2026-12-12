import assert from "node:assert/strict";
export function verifyProfile(members, root, demo) {
  assert(members.has(`${root}/src/${demo ? "main" : "live"}.tsx`), "入口未打包");
  for (const member of members) {
    if (member.startsWith(`${root}/src/`)) {
      const live = member === `${root}/src/live.tsx` || member.startsWith(`${root}/src/live/`);
      assert(live !== demo, `运行入口与离线样例混用 ${member}`);
    }
    if (demo)
      assert(
        !/^packages\/session\/src\/(?:AccessGate|http|identity)\./.test(member),
        `离线包引入会话网络 ${member}`,
      );
  }
  if (!demo) assert(members.has("packages/session/src/AccessGate.tsx"), "生产入口须经过身份校验");
}
