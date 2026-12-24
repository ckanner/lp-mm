import assert from "node:assert/strict";
import { execFileSync } from "node:child_process";
import { mkdtempSync, readFileSync, rmSync, writeFileSync } from "node:fs";
import { createServer, get } from "node:https";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { serve } from "./loopback.mjs";

const temp = mkdtempSync(join(tmpdir(), "lpmm-test-"));
async function probe(app, port, prefix, cert, key) {
  const hits = [];
  const upstream = createServer(
    { cert: readFileSync(cert), key: readFileSync(key) },
    (req, res) => {
      hits.push(req.url);
      res.writeHead(401, { "Content-Type": "application/json" });
      res.end('{"code":"UNAUTHENTICATED","requestId":"test"}');
    },
  );
  await new Promise((resolve, reject) => {
    upstream.once("error", reject);
    upstream.listen(0, "127.0.0.1", resolve);
  });
  try {
    const server = await serve(app, {
      LPMM_LOCAL_CERT: cert,
      LPMM_LOCAL_KEY: key,
      LPMM_LOCAL_CA: cert,
      [`LPMM_${app.toUpperCase()}_API`]: `https://127.0.0.1:${upstream.address().port}`,
    });
    try {
      const hostname = `${app}.localhost`;
      const probe = (path, host = `${hostname}:${port}`) =>
        new Promise((resolve, reject) => {
          get(
            {
              hostname: "127.0.0.1",
              servername: hostname,
              port,
              ca: readFileSync(cert),
              headers: { host },
              path,
            },
            (res) => {
              res.resume();
              resolve(res.statusCode);
            },
          ).once("error", reject);
        });
      assert.equal(await probe("/app"), 200);
      assert.equal(await probe(`${prefix}/session`), 401);
      assert.equal(await probe(`${prefix}/session`, "invalid.localhost"), 403);
      for (const other of ["/v1", "/ops/v1", "/wallet/v1"].filter((path) => path !== prefix))
        await probe(`${other}/session`);
      assert.deepEqual(hits, [`${prefix}/session`]);
      console.log(`${app} HTTPS 同源转发已验证，跨入口请求未抵达上游`);
    } finally {
      await server.close();
    }
  } finally {
    await new Promise((resolve) => upstream.close(resolve));
  }
}
try {
  const cert = join(temp, "cert.pem"),
    key = join(temp, "key.pem"),
    config = join(temp, "openssl.cnf");
  writeFileSync(
    config,
    `[req]
prompt=no
distinguished_name=dn
x509_extensions=extension
[dn]
CN=localhost
[extension]
subjectAltName=IP:127.0.0.1,DNS:ops.localhost,DNS:platform.localhost,DNS:wallet.localhost
basicConstraints=critical,CA:TRUE
`,
  );
  execFileSync(
    "openssl",
    [
      "req",
      "-x509",
      "-newkey",
      "rsa:2048",
      "-nodes",
      "-days",
      "1",
      "-keyout",
      key,
      "-out",
      cert,
      "-config",
      config,
    ],
    { stdio: "ignore" },
  );
  await probe("platform", 5173, "/v1", cert, key);
  await probe("ops", 5174, "/ops/v1", cert, key);
  await probe("wallet", 5175, "/wallet/v1", cert, key);
} finally {
  rmSync(temp, { recursive: true, force: true });
}
