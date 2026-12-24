import { execFileSync } from "node:child_process";
import { readFileSync, writeFileSync } from "node:fs";
import { join } from "node:path";

/** A disposable self-signed certificate, made at run time and never stored. */
export function cert(root, name, alternatives) {
  const key = join(root, name + ".key");
  const pem = join(root, name + ".crt");
  const config = join(root, name + ".conf");
  writeFileSync(
    config,
    `[req]
prompt=no
distinguished_name=dn
x509_extensions=extension
[dn]
CN=localhost
[extension]
subjectAltName=${alternatives}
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
      pem,
      "-config",
      config,
    ],
    { stdio: "ignore" },
  );
  return { key: readFileSync(key), cert: readFileSync(pem), pem };
}
