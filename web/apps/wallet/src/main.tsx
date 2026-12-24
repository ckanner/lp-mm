import { mount } from "@lpmm/ui/mount";
import { createLinks } from "@lpmm/wallet/links";
import { WalletApp } from "@lpmm/wallet/WalletApp";
import { sampleGateway } from "./sample";

const links = createLinks();
const name = new URLSearchParams(window.location.search).get("case");
mount(<WalletApp gateway={sampleGateway(name)} links={links} sample />);
