import { expect, test } from "vitest";
import { checksummed, keccak } from "../../src/checksum";

/** The digest as it is usually printed: every lane starts with its lowest byte. */
const hex = (text: string) =>
  keccak(text)
    .flatMap((lane) => [0, 1, 2, 3, 4, 5, 6, 7].map((i) => (lane >> BigInt(8 * i)) & 0xffn))
    .map((byte) => byte.toString(16).padStart(2, "0"))
    .join("");

test("散列与公开的 Keccak-256 结果一致，不是 SHA3-256", () => {
  expect(hex("")).toBe("c5d2460186f7233c927e7db2dcc703c0e500b653ca82273b7bfad8045d85a470");
  expect(hex("abc")).toBe("4e03657aea45a94fc7d47ba826c8d667c0d1e6e33a64a036ec44f58fa12d6c45");
  expect(hex("transfer(address,uint256)")).toMatch(/^a9059cbb/);
});

test("ERC-55 公布的样例全部通过，改动任一字母的大小写即不通过", () => {
  for (const address of [
    "0x52908400098527886E0F7030069857D2E4169EE7",
    "0x8617E340B3D01FA5F11F306F4090FD50E238070D",
    "0xde709f2102306220921060314715629080e2fb77",
    "0x27b1fdb04752bbc536007a920d24acb045561c26",
    "0x5aAeb6053F3E94C9b9A09f33669435E7Ef1BeAed",
    "0xfB6916095ca1df60bB79Ce92cE3Ea74c37c5d359",
    "0xdbF03B407c01E7cD3CBea99509d93f8DDDC8C6FB",
    "0xD1220A0cf47c7B9Be7A2E6BA89F429762e7b9aDb",
  ]) {
    expect(checksummed(address), address).toBe(true);
    for (let i = 2; i < address.length; i++) {
      const letter = address[i] as string;
      const other = letter === letter.toLowerCase() ? letter.toUpperCase() : letter.toLowerCase();
      if (other !== letter)
        expect(checksummed(address.slice(0, i) + other + address.slice(i + 1)), `${i}`).toBe(false);
    }
  }
  for (const address of [`0x${"0".repeat(40)}`, "0x1", `0x${"g".repeat(40)}`])
    expect(checksummed(address), address).toBe(false);
});
