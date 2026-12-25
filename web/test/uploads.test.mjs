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
import { launch, sourceOf } from "../scripts/site-server.mjs";
import { cert } from "./siteCert.mjs";

// The real server and the contract limits around a page of one line, so this
// also runs in the mutation workspace, which holds no build.
const root = mkdtempSync(join(tmpdir(), "lpmm-uploads-"));
afterAll(() => rmSync(root, { recursive: true, force: true }));
const site = cert(root, "site", "DNS:wallet.localhost,DNS:ops.localhost");
const api = cert(root, "api", "IP:127.0.0.1");
const page = '<title>Octoport</title><meta name="lpmm-environment" content="sandbox" />';
function build(folder, html, entry = "wallet") {
  mkdirSync(join(folder, entry, "assets"), { recursive: true });
  writeFileSync(join(folder, entry, "index.html"), html);
  writeFileSync(
    join(folder, entry, "site.json"),
    JSON.stringify({
      entry,
      files: { "index.html": createHash("sha256").update(html).digest("hex") },
      limits: bodyLimits,
    }),
  );
}
build(root, page);
build(root, page, "ops");

function send(listen, host, path, options = {}) {
  return new Promise((accept, reject) => {
    const req = request(
      {
        host: "127.0.0.1",
        port: listen,
        ca: site.cert,
        servername: host.split(":")[0],
        path,
        agent: false,
        method: options.method ?? "GET",
        headers: { host, ...options.headers },
      },
      (res) => {
        const parts = [];
        res.on("data", (part) => parts.push(part));
        res.on("end", () => {
          const raw = Buffer.concat(parts);
          accept({ status: res.statusCode, headers: res.headers, body: raw.toString(), raw });
        });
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

test("合成资料的提示只有写明生产才去掉，写错或页面没有标记时拒绝启动", async (t) => {
  const listen = await free();
  const host = `wallet.localhost:${listen}`;
  const env = {
    LPMM_SITE_CERT: site.pem,
    LPMM_SITE_KEY: join(root, "site.key"),
    LPMM_SITE_CA: api.pem,
    LPMM_SITE_PORT: String(listen),
    LPMM_SITE_ORIGIN: `https://${host}`,
    LPMM_SITE_API: "https://127.0.0.1:1",
  };
  for (const [word, shown] of [
    [undefined, "sandbox"],
    ["sandbox", "sandbox"],
    ["production", "production"],
  ]) {
    const server = launch(
      ["wallet"],
      { ...env, ...(word ? { LPMM_SITE_ENVIRONMENT: word } : {}) },
      root,
    );
    t.onTestFinished(() => server.close());
    await once(server, "listening");
    const { status, body } = await send(listen, host, "/app");
    assert.deepEqual([status, body], [200, page.replace("sandbox", shown)]);
    server.close();
    await once(server, "close");
  }
  for (const word of ["", "prod", "Production"])
    assert.throws(
      () => launch(["wallet"], { ...env, LPMM_SITE_ENVIRONMENT: word }, root),
      /运行环境只能是/,
    );
  for (const html of ["<title>Octoport</title>", page + page]) {
    const folder = mkdtempSync(join(root, "unmarked-"));
    build(folder, html);
    assert.throws(() => launch(["wallet"], env, folder), /缺少运行环境标记/);
  }
});

test("只有附件路由按大附件计数，与契约一致", () => {
  const large = Object.entries(bodyLimits).filter(([, limit]) => limit > 1024 * 1024);
  assert.deepEqual(large.map(([route]) => route).sort(), [
    "PUT /wallet/v1/kyc/attachments/:attachmentId",
    "PUT /wallet/v1/recovery/attachments/:attachmentId",
  ]);
});

// An IPv6 customer owns a whole network and must not count once per address.
test("来源按 IPv4 单地址、IPv6 的 /64 归并", () => {
  for (const [client, source] of Object.entries({
    "192.0.2.1": "192.0.2.1",
    "2001:db8:1:2:3:4:5:6": "2001:db8:1:2",
    "2001:0DB8:1:2::9": "2001:db8:1:2",
    "2001:db8:1::9": "2001:db8:1:0",
    "2001:db8:1:3::9": "2001:db8:1:3",
    "2001:db8::1:2:3:4:5": "2001:db8:0:1",
    "64:ff9b::192.0.2.1": "64:ff9b:0:0",
    "fe80::1%en0": "fe80:0:0:0",
    "::1": "0:0:0:0",
  }))
    assert.equal(sourceOf(client), source, client);
});

test("导出的表格原样转发，摘要、长度与文件名不丢，上游自己的头不外传", async (t) => {
  const file = Buffer.from('\u{feff}"交易编号"\r\n"D1"\r\n');
  const digest = `sha-256=:${createHash("sha256").update(file).digest("base64")}:`;
  const back = createServer(api, (_, res) => {
    res.writeHead(200, {
      "content-type": "text/csv; charset=utf-8",
      "content-disposition": 'attachment; filename="transactions.csv"',
      "content-digest": digest,
      "content-length": file.length,
      "x-internal": "kept here",
    });
    res.end(file);
  });
  back.listen(0, "127.0.0.1");
  await once(back, "listening");
  t.onTestFinished(() => back.close());
  const listen = await free();
  const host = `wallet.localhost:${listen}`;
  const server = launch(
    ["wallet"],
    {
      LPMM_SITE_CERT: site.pem,
      LPMM_SITE_KEY: join(root, "site.key"),
      LPMM_SITE_CA: api.pem,
      LPMM_SITE_PORT: String(listen),
      LPMM_SITE_ORIGIN: `https://${host}`,
      LPMM_SITE_API: `https://127.0.0.1:${back.address().port}`,
    },
    root,
  );
  t.onTestFinished(() => server.close());
  await once(server, "listening");
  const reply = await send(listen, host, "/wallet/v1/transactions/export?zone=UTC");
  assert.equal(reply.status, 200);
  assert.equal(reply.body, file.toString());
  assert.equal(reply.headers["content-digest"], digest);
  assert.equal(reply.headers["content-length"], String(file.length));
  assert.equal(reply.headers["content-disposition"], 'attachment; filename="transactions.csv"');
  assert.equal(reply.headers["cache-control"], "no-store");
  assert.equal(reply.headers["x-internal"], undefined);
});

// The console clears the picture in time, and says when a page looks empty.
test("附件图像逐字节转发，总页数、几乎同色的提示与到期时刻不丢", async (t) => {
  const file = Buffer.from([0x89, 0x50, 0x4e, 0x47, 0xff, 0x00]);
  const about = {
    "x-page-count": "12",
    "x-page-plain": "true",
    "x-page-expires": "2026-12-25T00:02:00.000Z",
  };
  const back = createServer(api, (_, res) => {
    res.writeHead(200, { ...about, "content-type": "image/png", "x-internal": "kept here" });
    res.end(file);
  });
  back.listen(0, "127.0.0.1");
  await once(back, "listening");
  t.onTestFinished(() => back.close());
  const listen = await free();
  const host = `ops.localhost:${listen}`;
  const server = launch(
    ["ops"],
    {
      LPMM_SITE_CERT: site.pem,
      LPMM_SITE_KEY: join(root, "site.key"),
      LPMM_SITE_CA: api.pem,
      LPMM_SITE_PORT: String(listen),
      LPMM_SITE_ORIGIN: `https://${host}`,
      LPMM_SITE_API: `https://127.0.0.1:${back.address().port}`,
    },
    root,
  );
  t.onTestFinished(() => server.close());
  await once(server, "listening");
  const reply = await send(listen, host, "/ops/v1/wallet/attachment-views", {
    method: "POST",
    headers: { origin: `https://${host}`, "content-type": "application/json" },
    body: "{}",
  });
  assert.equal(reply.status, 200);
  assert.deepEqual(reply.raw, file);
  for (const [name, value] of Object.entries({ ...about, "content-type": "image/png" }))
    assert.equal(reply.headers[name], value, name);
  assert.equal(reply.headers["cache-control"], "no-store");
  assert.equal(reply.headers["x-internal"], undefined);
});

// A slow line gets more time for the picture alone, and only once it has been drawn.
test("附件图像画好后有 60 秒传完，画好之前、被拒时与其他接口仍是 10 秒", async (t) => {
  const limits = [];
  const wait = vi.spyOn(AbortSignal, "timeout").mockImplementation((ms) => {
    const limit = new AbortController();
    limits.push({ ms, end: () => limit.abort(new Error("timeout")) });
    return limit.signal;
  });
  t.onTestFinished(() => wait.mockRestore());
  // The upstream sends half of an answer, or nothing at all.
  const open = [];
  let status = 200;
  const back = createServer(api, (req, res) => {
    req.resume();
    res.on("error", () => {});
    if (status) res.writeHead(status, { "content-type": "image/png" }).write("half");
    open.push(res);
  });
  back.listen(0, "127.0.0.1");
  await once(back, "listening");
  t.onTestFinished(() => back.close());
  const listen = await free();
  const host = `ops.localhost:${listen}`;
  const server = launch(
    ["ops"],
    {
      LPMM_SITE_CERT: site.pem,
      LPMM_SITE_KEY: join(root, "site.key"),
      LPMM_SITE_CA: api.pem,
      LPMM_SITE_PORT: String(listen),
      LPMM_SITE_ORIGIN: `https://${host}`,
      LPMM_SITE_API: `https://127.0.0.1:${back.address().port}`,
    },
    root,
  );
  t.onTestFinished(() => server.close());
  await once(server, "listening");
  const ask = async (path) => {
    limits.length = 0;
    const req = request({
      host: "127.0.0.1",
      port: listen,
      ca: site.cert,
      servername: "ops.localhost",
      path: `/ops/v1/wallet/${path}`,
      agent: false,
      method: "POST",
      headers: { host, origin: `https://${host}` },
    });
    req.end("{}");
    const reply = once(req, "response").then(async ([res]) => {
      let body = "";
      try {
        for await (const part of res) body += part;
      } catch {
        body += " cut off";
      }
      return [res.statusCode, body];
    });
    await vi.waitFor(() => assert.equal(open.length, 1));
    if (status)
      await vi.waitFor(() =>
        assert.equal(limits.length, path === "attachment-views" && status === 200 ? 2 : 1),
      );
    return { reply, back: open.pop(), times: limits.map((limit) => limit.ms) };
  };
  const drawn = await ask("attachment-views");
  assert.deepEqual(drawn.times, [10000, 60000]);
  limits[0].end();
  await new Promise((done) => setTimeout(done, 100));
  drawn.back.end(" and half");
  assert.deepEqual(await drawn.reply, [200, "half and half"]);
  const slow = await ask("attachment-views");
  limits[1].end();
  assert.deepEqual(await slow.reply, [200, "half cut off"]);
  const other = await ask("field-views");
  assert.deepEqual(other.times, [10000]);
  limits[0].end();
  assert.deepEqual(await other.reply, [200, "half cut off"]);
  status = 409;
  const refused = await ask("attachment-views");
  await new Promise((done) => setTimeout(done, 100));
  assert.deepEqual(refused.times, [10000]);
  limits[0].end();
  assert.deepEqual(await refused.reply, [409, "half cut off"]);
  status = 0;
  const silent = await ask("attachment-views");
  limits[0].end();
  assert.deepEqual(await silent.reply, [502, ""]);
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
  test(`附件同时最多转发四个，同一来源最多两个，超出立即 503 并断开，${name}后归还名额`, async (t) => {
    const deadlines = [];
    const waits = new Set();
    const wait = vi.spyOn(AbortSignal, "timeout").mockImplementation((ms) => {
      waits.add(ms);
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
      // The test speaks for customers from several places.
      LPMM_SITE_PROXY: "127.0.0.1",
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
    const put = (length, from) =>
      `PUT /wallet/v1/kyc/attachments/A1 HTTP/1.1\r\nHost: ${host}\r\nOrigin: https://${host}\r\nX-Lpmm-Client-IP: ${from}\r\nContent-Length: ${length}\r\n\r\n`;
    const places = ["192.0.2.1", "192.0.2.1", "2001:db8:1:2::1", "2001:db8:1:2::2"];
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
        ? [browser(places.map((from) => `${put(2, from)}{}`).join(""))]
        : places.map((from) => browser(put(size, from) + some));
      await held(4);
      return clients;
    };
    const refused = async (from, count) => {
      // Announced in full and never sent: the answer cannot wait for the body.
      const client = browser(put(size, from));
      const reply = await client.reply();
      assert.match(reply, /^HTTP\/1\.1 503 /);
      assert.match(reply, /\r\nretry-after: 10\r\n/i);
      assert.match(reply, /\r\nconnection: close\r\n/i);
      await client.ended();
      assert.equal(open.size, count);
    };
    for (let round = 0; round < 3; round += 1) {
      // The site may need a moment to notice what the test has just ended.
      await vi.waitFor(() => assert.equal(open.size, 0), { timeout: 5000 });
      await new Promise((next) => setTimeout(next, 50));
      const clients = await fill();
      await refused("192.0.2.9", 4);
      const origin = `https://${host}`;
      const from = { "x-lpmm-client-ip": "192.0.2.9" };
      assert.equal((await send(listen, host, "/app")).status, 200);
      const login = { method: "POST", headers: { origin, ...from }, body: "{}" };
      assert.equal((await send(listen, host, "/wallet/v1/session/login", login)).status, 200);
      const over = {
        method: "PUT",
        headers: { origin, ...from, "content-length": String(size + 1) },
      };
      assert.equal((await send(listen, host, "/wallet/v1/kyc/attachments/A1", over)).status, 413);
      // An attachment may take longer than everything else.
      assert.deepEqual([...waits].sort(), [10000, 30000]);
      await finish({ clients, held, deadlines, send: { rest: "a".repeat(size - some.length) } });
    }
    // One source that sends slowly, over any of its addresses, stops only itself.
    await vi.waitFor(() => assert.equal(open.size, 0), { timeout: 5000 });
    await new Promise((next) => setTimeout(next, 50));
    // Headers alone reach the upstream, which knows whether anybody has signed in.
    const slow = [browser(put(size, places[2])), browser(put(size, places[3]))];
    await held(2);
    await refused("2001:db8:1:2:ffff::3", 2);
    browser(put(size, "2001:db8:1:3::1") + some);
    await held(3);
    for (const client of slow) client.destroy();
    await held(1);
  });
