import assert from "node:assert/strict";
import { spawn } from "node:child_process";
import { writeSync } from "node:fs";
import { createInterface } from "node:readline";
import test from "node:test";
import { watchPlaywright } from "./loopback.mjs";

// Match the detached shell and stdin pipe in Playwright's webServer. No
// network listener: a timer stands in for a preview server's open handles.
if (process.argv[2] === "proxy") {
  watchPlaywright();
  process.on("exit", (code) => writeSync(1, `EXIT ${code}\n`));
  setTimeout(() => process.exit(9), 5000);
  writeSync(1, "READY\n");
} else if (process.argv[2] === "runner") {
  for (const site of ["platform", "ops"]) {
    spawn('"$NODE" "$PROBE" proxy "$SITE"', {
      shell: true,
      detached: true,
      env: { ...process.env, NODE: process.execPath, PROBE: import.meta.filename, SITE: site },
      stdio: ["pipe", "inherit", "inherit"],
    });
  }
} else {
  test("联验主进程被强制结束时，独立进程组的预览也自行退出", { timeout: 15000 }, async (t) => {
    const runner = spawn(process.execPath, [import.meta.filename, "runner"], {
      stdio: ["ignore", "pipe", "inherit"],
    });
    t.after(() => {
      if (runner.exitCode === null && runner.signalCode === null) runner.kill("SIGKILL");
    });
    const lines = createInterface({ input: runner.stdout })[Symbol.asyncIterator]();
    for (let n = 0; n < 2; n++) assert.equal((await lines.next()).value, "READY");
    assert(runner.kill("SIGKILL"));
    for (let n = 0; n < 2; n++) assert.equal((await lines.next()).value, "EXIT 1");
  });
}
