import { mount } from "@lpmm/ui/mount";
import { WalletApp } from "@lpmm/wallet/WalletApp";
import { sampleGateway } from "./sample";

const name = new URLSearchParams(window.location.search).get("case");
mount(<WalletApp gateway={sampleGateway(name)} sample />);
