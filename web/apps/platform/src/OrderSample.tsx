import { Orders } from "@lpmm/trading/Orders";
import { archiveSample } from "./archiveSample";
import { customerAccount } from "./sampleAccount";

export default function OrderSample() {
  return (
    <Orders
      {...customerAccount}
      authorizationVersion="V-1"
      pairs={["BTC/USDT", "ETH/USDT", "USDT/HKD"]}
      gateway={archiveSample}
      canDownload
    />
  );
}
