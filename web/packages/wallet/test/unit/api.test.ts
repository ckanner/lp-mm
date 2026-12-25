import { readFileSync } from "node:fs";
import { expect, test } from "vitest";
import { calls, upload } from "../../src/api";

test("每个调用的路由、请求与答复和契约服务定义一致", () => {
  const source = readFileSync("../contracts/wallet_routes.proto", "utf8");
  const served = new Map(
    [
      ...source.matchAll(
        /rpc \w+\((\w+)\) returns \((\w+)\) \{ option \(api\.(\w+)\) = "([^"]+)"; \}/g,
      ),
    ].map(([, input, output, method, path]) => [
      `${method?.toUpperCase()} ${path}`,
      [input, output],
    ]),
  );
  expect(served.size).toBeGreaterThan(20);
  for (const { route, input, output } of [...Object.values(calls), upload])
    expect([input.name, output.name], route).toEqual(served.get(route));
});
