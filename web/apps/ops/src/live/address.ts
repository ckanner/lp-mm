// Local address-validation profiles only. These checks cannot prove ownership.
// Keep the network list in sync with the registry used by the server.
export function networkAllowed(asset: string, network: string) {
  return (
    (asset === "BTC" && network === "BITCOIN") ||
    ((asset === "USDT" || asset === "ETH") && network === "ETHEREUM")
  );
}
export function validAddress(asset: string, network: string, address: string) {
  if (!networkAllowed(asset, network)) return false;
  if (network === "BITCOIN") return bitcoin(address);
  if (!/^0x[0-9a-fA-F]{40}$/.test(address) || /^0x0{40}$/.test(address)) return false;
  const raw = address.slice(2);
  const state = addressHash(raw.toLowerCase());
  for (let index = 0; index < raw.length; index++) {
    const char = raw.charAt(index);
    if (!/[a-fA-F]/.test(char)) continue;
    const lane = state[Math.floor(index / 16)] as bigint;
    const bit = 8 * Math.floor((index % 16) / 2) + (index % 2 === 0 ? 7 : 3);
    const upper = (lane & (1n << BigInt(bit))) !== 0n;
    if (upper !== (char === char.toUpperCase())) return false;
  }
  return true;
}

const alphabet = "qpzry9x8gf2tvdw0s3jn54khce6mua7l";
function bitcoin(address: string) {
  // Mainnet v0, 20- or 32-byte witness program and a Bech32 checksum.
  if (!address.startsWith("bc1q") || (address.length !== 42 && address.length !== 62)) return false;
  let sum = 1;
  function accumulate(word: number) {
    const top = sum >>> 25;
    sum = ((sum & 0x1ffffff) << 5) ^ word;
    let bit = 1;
    for (const polynomial of [0x3b6a57b2, 0x26508e6d, 0x1ea119fa, 0x3d4233dd, 0x2a1462b3]) {
      if (top & bit) sum ^= polynomial;
      bit <<= 1;
    }
  }
  for (const word of [3, 3, 0, 2, 3]) accumulate(word);
  for (let i = 3; i < address.length; i++) {
    const word = alphabet.indexOf(address.charAt(i));
    if (word < 0 || (address.length === 62 && i === 55 && (word & 15) !== 0)) return false;
    accumulate(word);
  }
  return sum === 1;
}

const constants = [
  0x0000000000000001n,
  0x0000000000008082n,
  0x800000000000808an,
  0x8000000080008000n,
  0x000000000000808bn,
  0x0000000080000001n,
  0x8000000080008081n,
  0x8000000000008009n,
  0x000000000000008an,
  0x0000000000000088n,
  0x0000000080008009n,
  0x000000008000000an,
  0x000000008000808bn,
  0x800000000000008bn,
  0x8000000000008089n,
  0x8000000000008003n,
  0x8000000000008002n,
  0x8000000000000080n,
  0x000000000000800an,
  0x800000008000000an,
  0x8000000080008081n,
  0x8000000000008080n,
  0x0000000080000001n,
  0x8000000080008008n,
];
function rotate(value: bigint, bits: bigint) {
  return BigInt.asUintN(64, (value << bits) | (value >> (64n - bits)));
}
function addressHash(hex: string) {
  // ERC-55 hashes exactly forty lowercase ASCII characters. The fixed input
  // occupies five lanes in one 136-byte legacy Keccak-256 block.
  const state = new BigUint64Array(25);
  const read = (index: number) => state[index] as bigint;
  for (let i = 0; i < 40; i++) {
    const lane = Math.floor(i / 8);
    state[lane] = read(lane) | (BigInt(hex.charCodeAt(i)) << BigInt(8 * (i % 8)));
  }
  state[5] = 1n;
  state[16] = 1n << 63n;
  for (const constant of constants) {
    const parity = new BigUint64Array(5);
    for (let x = 0; x < 5; x++)
      parity[x] = read(x) ^ read(x + 5) ^ read(x + 10) ^ read(x + 15) ^ read(x + 20);
    for (let x = 0; x < 5; x++) {
      const delta = (parity[(x + 4) % 5] as bigint) ^ rotate(parity[(x + 1) % 5] as bigint, 1n);
      for (let k = x; k < 25; k += 5) state[k] = read(k) ^ delta;
    }
    let x = 1,
      y = 0,
      moving = read(1);
    for (let t = 0; t < 24; t++) {
      [x, y] = [y, (2 * x + 3 * y) % 5];
      const slot = x + 5 * y,
        prior = read(slot);
      state[slot] = rotate(moving, BigInt((((t + 1) * (t + 2)) / 2) % 64));
      moving = prior;
    }
    for (let row = 0; row < 25; row += 5) {
      const lanes = state.slice(row, row + 5);
      for (let col = 0; col < 5; col++)
        state[row + col] =
          (lanes[col] as bigint) ^
          (~(lanes[(col + 1) % 5] as bigint) & (lanes[(col + 2) % 5] as bigint));
    }
    state[0] = read(0) ^ constant;
  }
  return state;
}
