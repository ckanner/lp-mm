// Offline reviewer. Neither this process nor its private file belongs on an API host.
import { createPrivateKey, createPublicKey, generateKeyPairSync, sign, verify } from "node:crypto";
import { readFileSync, writeFileSync, lstatSync } from "node:fs";

const [action, key, cut, btc, usdt, net] = process.argv.slice(2);
const options = { mode: 0o600, flag: "wx" };
function assert(ok) {
  if (!ok) throw Error();
}
try {
  if (action === "generate" && key && !cut) {
    const pair = generateKeyPairSync("ed25519");
    writeFileSync(key, pair.privateKey.export({ format: "pem", type: "pkcs8" }), options);
    writeFileSync(key + ".pub", pair.publicKey.export({ format: "pem", type: "spki" }), options);
  } else if (action === "sign" && net !== undefined) {
    const info = lstatSync(key);
    assert(info.isFile() && info.uid === process.getuid() && (info.mode & 0o077) === 0);
    const priv = createPrivateKey(readFileSync(key));
    const data = readFileSync(cut);
    const v = JSON.parse(data);
    assert(priv.asymmetricKeyType === "ed25519" && v.purpose === "LP-MM/resume/local/v1" &&
      v.node === "simulation-1" && v.entity === "issuer" && v.btc === btc && v.usdt === usdt &&
      v.net === net && Date.now() * 1000 < v.expires);
    writeFileSync(cut + ".sig", sign(null, data, priv), options);
  } else if (action === "verify") {
    const { cert, body, signature } = JSON.parse(readFileSync(0));
    const pub = createPublicKey(cert);
    assert(pub.asymmetricKeyType === "ed25519" && verify(null, Buffer.from(body), pub, Buffer.from(signature, "hex")));
  } else if (action === "pin") {
    const cert = readFileSync(0, "utf8");
    assert(cert.startsWith("-----BEGIN PUBLIC KEY-----"));
    const pub = createPublicKey(cert);
    assert(pub.asymmetricKeyType === "ed25519");
    process.stdout.write(pub.export({ format: "pem", type: "spki" }));
  } else throw Error();
} catch {
  console.error("独立复核未通过。检查模拟范围、金额、时效、文件和签名。");
  process.exitCode = 1;
}
