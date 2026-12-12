import {
  decodeError,
  decodeQuote,
  encodeOrder,
  encodeQuoteRequest,
  resolveOrder,
} from "@lpmm/contracts";
import { decodeOrderPage, historicalReceipt } from "@lpmm/contracts/orders";
import {
  type Account as Beneficiary,
  decodePairs,
  type Pair,
  validID,
} from "@lpmm/contracts/session";
import type { Access, Options } from "@lpmm/session/identity";
import type { OrdersGateway } from "@lpmm/trading/archive";
import { pair } from "@lpmm/trading/pricing";
import type { Account, Gateway } from "@lpmm/trading/trade";

function original(id: string) {
  if (!validID(id)) throw new TypeError("编号不合法");
  return id;
}
const general = { price: 18, quantity: 18, amount: 18 };
export function portfolio(access: Access, account: Beneficiary) {
  const { organization, principal } = access.profile;
  const subject = Object.freeze({ organization, principal, account: account.id });
  const request = (path: string, input: Options) =>
    access.request(path, { ...input, account: subject.account });
  async function directory(signal: AbortSignal) {
    const { status, body } = await request("/pairs", { signal });
    if (status !== 200) throw new Error("暂时无法读取授权币对");
    return decodePairs(body);
  }
  function trading(market: Pair, all: readonly Pair[]): Account {
    const p = market.precision;
    async function quotation(path: string, options: Options) {
      const { status, body } = await request(path, options);
      return status === 200 ? decodeQuote(body, p) : decodeError(status, body, p);
    }
    const gateway: Gateway = {
      async quote(input, signal) {
        if (input.pair !== pair(market)) throw new Error("交易币对不匹配");
        return quotation("/quotes", { body: encodeQuoteRequest(input, p), signal });
      },
      refresh: (id, signal) => quotation(`/quotes/${original(id)}`, { signal }),
      async place(intent) {
        const { status, body } = await request("/orders", { body: encodeOrder(intent, p) });
        return resolveOrder(status, body, intent, p);
      },
      async lookup(id) {
        const { status, body } = await request(`/orders/by-client-id/${original(id)}`, {});
        if (status !== 200) return;
        const receipt = historicalReceipt(body, all);
        return receipt.clientOrderId === id ? receipt : undefined;
      },
    };
    return { subject, name: account.name, gateway };
  }
  function archive(markets: readonly Pair[]): OrdersGateway {
    async function receipt(path: string, signal: AbortSignal) {
      const { status, body } = await request(path, { signal });
      return status === 200 ? historicalReceipt(body, markets) : decodeError(status, body, general);
    }
    return {
      async list(filters, signal) {
        const query = new URLSearchParams();
        for (const [key, value] of Object.entries(filters))
          if (value) query.set(key, String(value));
        const { status, body } = await request("/orders", { signal, query });
        return status === 200
          ? decodeOrderPage(body, markets, filters)
          : decodeError(status, body, general);
      },
      detail: (id, signal) => receipt(`/orders/${original(id)}`, signal),
      lookup: (id, signal) => receipt(`/orders/by-client-id/${original(id)}`, signal),
      async confirmation(id, signal) {
        const { status, body } = await request(`/orders/${original(id)}/confirmation`, {
          signal,
          csv: true,
        });
        return status === 200 ? body : decodeError(status, body, general);
      },
    };
  }
  return { account, subject, directory, trading, archive };
}
