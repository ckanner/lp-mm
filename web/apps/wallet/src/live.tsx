import { mount } from "@lpmm/ui/mount";
import { gateway } from "@lpmm/wallet/gateway";
import { WalletApp } from "@lpmm/wallet/WalletApp";

// Drop any query. The fragment holds the page.
window.history.replaceState(null, "", `/app${window.location.hash}`);
mount(<WalletApp gateway={gateway} />);
