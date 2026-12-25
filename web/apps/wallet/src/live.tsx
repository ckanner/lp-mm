import { mount } from "@lpmm/ui/mount";
import { gateway } from "@lpmm/wallet/gateway";
import { createLinks } from "@lpmm/wallet/links";
import { WalletApp } from "@lpmm/wallet/WalletApp";

// First of all, take the token of a letter out of the address. Then drop any
// query. The fragment holds the page.
const links = createLinks();
window.history.replaceState(null, "", `/app${window.location.hash}`);
// Anything but the one word keeps the warning not to use real papers.
const environment = document.querySelector<HTMLMetaElement>('meta[name="lpmm-environment"]');
const sandbox = environment?.content !== "production";
mount(<WalletApp gateway={gateway} links={links} sandbox={sandbox} />);
