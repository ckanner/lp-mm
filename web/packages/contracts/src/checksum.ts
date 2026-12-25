const mask = (1n << 64n) - 1n;
const turn = (lane: bigint, by: number) =>
  ((lane << BigInt(by)) | (lane >> BigInt(64 - by))) & mask;

/** The original Keccak-256, not SHA3-256, of ASCII text that is shorter than one block. */
export function keccak(text: string): readonly bigint[] {
  const lanes = Array.from({ length: 25 }, () => 0n);
  const at = (index: number) => lanes[index] as bigint;
  const mix = (index: number, value: bigint) => {
    lanes[index] = at(index) ^ value;
  };
  for (let i = 0; i < text.length; i++)
    mix(i >> 3, BigInt(text.charCodeAt(i)) << BigInt(8 * (i & 7)));
  mix(text.length >> 3, 1n << BigInt(8 * (text.length & 7)));
  mix(16, 1n << 63n);
  let bits = 1;
  for (let round = 0; round < 24; round++) {
    const columns = [0, 1, 2, 3, 4].map((x) =>
      [0, 5, 10, 15, 20].reduce((c, y) => c ^ at(x + y), 0n),
    );
    const column = (x: number) => columns[x % 5] as bigint;
    for (let i = 0; i < 25; i++) mix(i, column(i + 4) ^ turn(column((i % 5) + 1), 1));
    // Every lane but the first moves on to another place, turned further each time.
    let [x, y, moved] = [1, 0, at(1)];
    for (let step = 1; step <= 24; step++) {
      [x, y] = [y, (2 * x + 3 * y) % 5];
      const next = at(x + 5 * y);
      lanes[x + 5 * y] = turn(moved, ((step * (step + 1)) / 2) % 64);
      moved = next;
    }
    for (let row = 0; row < 25; row += 5) {
      const [a, b, c, d, e] = lanes.slice(row, row + 5) as [bigint, bigint, bigint, bigint, bigint];
      lanes.splice(row, 5, a ^ (~b & c), b ^ (~c & d), c ^ (~d & e), d ^ (~e & a), e ^ (~a & b));
    }
    for (let power = 0; power < 7; power++) {
      if (bits & 1) mix(0, 1n << BigInt(2 ** power - 1));
      bits = bits & 0x80 ? ((bits << 1) ^ 0x71) & 0xff : bits << 1;
    }
  }
  return lanes.slice(0, 4);
}

/** ERC-55: only the mixed case can tell a mistyped address. Nobody owns the zero address. */
export function checksummed(address: string): boolean {
  if (!/^0x[0-9a-fA-F]{40}$/.test(address) || /^0x0+$/.test(address)) return false;
  const digits = address.slice(2);
  const digest = keccak(digits.toLowerCase());
  return [...digits].every((digit, i) => {
    const byte = Number(((digest[i >> 4] as bigint) >> BigInt(8 * ((i >> 1) & 7))) & 0xffn);
    const capital = (i % 2 ? byte & 0xf : byte >> 4) >= 8;
    return !/[a-f]/i.test(digit) || capital === /[A-F]/.test(digit);
  });
}
