export const depth = (source = "binance", observedAt = new Date().toISOString()) => ({
  pair: "BTC/USDT",
  source,
  observedAt,
  serverTime: observedAt,
  expiresAt: new Date(Date.parse(observedAt) + 5000).toISOString(),
  bids: [
    { price: "69999.99", quantity: "0.0301" },
    { price: "69999.98", quantity: "0.03" },
  ],
  asks: [
    { price: "70000.00", quantity: "0.01" },
    { price: "70001.01", quantity: "0.015" },
  ],
});
