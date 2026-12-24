import assert from "node:assert/strict";
import { createHash } from "node:crypto";
import { once } from "node:events";
import { mkdirSync, mkdtempSync, rmSync, writeFileSync } from "node:fs";
import { createServer, request } from "node:https";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { connect } from "node:tls";
import { afterAll, test, vi } from "vitest";
import { bodyLimits } from "../packages/contracts/gen/wallet_spec.ts";
import { launch } from "../scripts/site-server.mjs";
import { cert } from "./siteCert.mjs";

// The real server and the contract limits around a page of one line, so this
// also runs in the mutation workspace, which holds no build.
const root = mkdtempSync(join(tmpdir(), "lpmm-uploads-"));
afterAll(() => rmSync(root, { recursive: true, force: true }));
const site = cert(root, "site", "DNS:wallet.localhost");
const api = cert(root, "api", "IP:127.0.0.1");
const page = "<title>Octoport</title>";
mkdirSync(join(root, "wallet/assets"), { recursive: true });
writeFileSync(join(root, "wallet/index.html"), page);
writeFileSync(
  join(root, "wallet/site.json"),
  JSON.stringify({
    entry: "wallet",
    files: { "index.html": createHash("sha256").update(page).digest("hex") },
    limits: bodyLimits,
  }),
);

function send(listen, host, path, options = {}) {
  return new Promise((accept, reject) => {
    const req = request(
      {
        host: "127.0.0.1",
        port: listen,
        ca: site.cert,
        servername: "wallet.localhost",
        path,
        agent: false,
        method: options.method ?? "GET",
        headers: { host, ...options.headers },
      },
      (res) => {
        res.resume();
        res.on("end", () => accept({ status: res.statusCode, headers: res.headers }));
      },
    );
    req.on("error", reject);
    req.end(options.body);
  });
}

async function free() {
  const socket = createServer().listen(0, "127.0.0.1");
  await once(socket, "listening");
  const { port } = socket.address();
  socket.close();
  await once(socket, "close");
  return port;
}

test("只有附件路由按大附件计数，与契约一致", () => {
  const large = Object.entries(bodyLimits).filter(([, limit]) => limit > 1024 * 1024);
  assert.deepEqual(large.map(([route]) => route).sort(), [
    "PUT /wallet/v1/kyc/attachments/:attachmentId",
    "PUT /wallet/v1/recovery/attachments/:attachmentId",
  ]);
});

// Every way an attachment can end has to give its slot back, once.
const attachments = {
  成功: async ({ clients, held, send }) => {
    for (const client of clients) client.write(send.rest);
    for (const row of await held(4, true)) row.res.end("{}");
    for (const client of clients) assert.match(await client.reply(), /^HTTP\/1\.1 200 /);
  },
  上游断开: async ({ clients, held }) => {
    for (const row of await held(4)) row.req.socket.destroy();
    for (const client of clients) {
      assert.match(await client.reply(), /^HTTP\/1\.1 502 /);
      await client.ended();
    }
  },
  上游未收完即拒绝: async ({ clients, held }) => {
    for (const row of await held(4)) {
      row.res.writeHead(503, {
        date: "Thu, 01 Jan 2099 00:00:00 GMT",
        "retry-after": "7",
        "content-type": "application/json",
      });
      row.res.end("{}");
    }
    for (const client of clients) {
      const reply = await client.reply();
      assert.match(reply, /^HTTP\/1\.1 503 /);
      assert.match(reply, /\r\nretry-after: 7\r\n/i);
      // The time is the site's own.
      assert.match(reply, /\r\ndate: /i);
      assert.doesNotMatch(reply, /2099/);
      await client.ended();
    }
  },
  上游超时: async ({ clients, deadlines }) => {
    for (const deadline of deadlines.splice(0)) deadline.abort(new Error("timeout"));
    for (const client of clients) {
      assert.match(await client.reply(), /^HTTP\/1\.1 502 /);
      await client.ended();
    }
  },
  浏览器中途断开: async ({ clients }) => {
    for (const client of clients) client.destroy();
  },
  同一连接排队后断开: async ({ clients }) => {
    clients[0].destroy();
  },
};
for (const [name, finish] of Object.entries(attachments))
  test(`附件同时最多转发四个，超出立即 503 并断开，${name}后归还名额`, async (t) => {
    const deadlines = [];
    const wait = vi.spyOn(AbortSignal, "timeout").mockImplementation(() => {
      const deadline = new AbortController();
      deadlines.push(deadline);
      return deadline.signal;
    });
    t.onTestFinished(() => wait.mockRestore());
    // The upstream answers ordinary requests and holds every attachment.
    const open = new Set();
    const back = createServer(api, (req, res) => {
      if (req.method !== "PUT") return res.end("{}");
      const row = { req, res, size: 0 };
      open.add(row);
      req.on("data", (part) => {
        row.size += part.length;
      });
      req.on("error", () => {});
      res.on("close", () => open.delete(row));
    });
    back.listen(0, "127.0.0.1");
    await once(back, "listening");
    t.onTestFinished(() => back.close());
    // Chosen while the upstream listens, or both could get the same port.
    const listen = await free();
    const host = `wallet.localhost:${listen}`;
    const env = {
      LPMM_SITE_CERT: site.pem,
      LPMM_SITE_KEY: join(root, "site.key"),
      LPMM_SITE_CA: api.pem,
      LPMM_SITE_PORT: String(listen),
      LPMM_SITE_ORIGIN: `https://${host}`,
    };
    const server = launch(
      ["wallet"],
      { ...env, LPMM_SITE_API: `https://127.0.0.1:${back.address().port}` },
      root,
    );
    await once(server, "listening");
    t.onTestFinished(() => server.close());
    const size = 5 * 1024 * 1024;
    const some = "a".repeat(9000);
    const put = (length) =>
      `PUT /wallet/v1/kyc/attachments/A1 HTTP/1.1\r\nHost: ${host}\r\nOrigin: https://${host}\r\nContent-Length: ${length}\r\n\r\n`;
    const browser = (text) => {
      const socket = connect({
        host: "127.0.0.1",
        port: listen,
        ca: site.cert,
        servername: "wallet.localhost",
      });
      t.onTestFinished(() => socket.destroy());
      let all = "";
      let closed = false;
      socket.on("close", () => {
        closed = true;
      });
      socket.on("error", () => {});
      socket.on("data", (part) => {
        all += part;
      });
      socket.write(text);
      return {
        write: (more) => socket.write(more),
        destroy: () => socket.destroy(),
        ended: () => vi.waitFor(() => assert(closed), { timeout: 5000 }),
        reply: () => vi.waitFor(() => assert.match(all, /\r\n\r\n/) ?? all, { timeout: 5000 }),
      };
    };
    const held = (count, complete = false) =>
      vi.waitFor(
        () => {
          assert.equal(open.size, count);
          assert([...open].every((row) => row.size === (complete ? size : row.size)));
          return [...open];
        },
        { timeout: 5000 },
      );
    const queued = name.startsWith("同一连接");
    const fill = async () => {
      const clients = queued
        ? [browser(`${put(2)}{}`.repeat(4))]
        : Array.from({ length: 4 }, () => browser(put(size) + some));
      await held(4);
      return clients;
    };
    const refused = async () => {
      // Announced in full and never sent: the answer cannot wait for the body.
      const client = browser(put(size));
      const reply = await client.reply();
      assert.match(reply, /^HTTP\/1\.1 503 /);
      assert.match(reply, /\r\nretry-after: 10\r\n/i);
      assert.match(reply, /\r\nconnection: close\r\n/i);
      await client.ended();
      assert.equal(open.size, 4);
    };
    for (let round = 0; round < 3; round += 1) {
      // The site may need a moment to notice what the test has just ended.
      await vi.waitFor(() => assert.equal(open.size, 0), { timeout: 5000 });
      await new Promise((next) => setTimeout(next, 50));
      const clients = await fill();
      await refused();
      const origin = `https://${host}`;
      assert.equal((await send(listen, host, "/app")).status, 200);
      const login = { method: "POST", headers: { origin }, body: "{}" };
      assert.equal((await send(listen, host, "/wallet/v1/session/login", login)).status, 200);
      const over = { method: "PUT", headers: { origin, "content-length": String(size + 1) } };
      assert.equal((await send(listen, host, "/wallet/v1/kyc/attachments/A1", over)).status, 413);
      await finish({ clients, held, deadlines, send: { rest: "a".repeat(size - some.length) } });
    }
  });
