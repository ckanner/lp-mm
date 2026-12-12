import { AccessGate } from "@lpmm/session/AccessGate";
import { mount } from "@lpmm/ui/Desk";

window.history.replaceState(null, "", "/app");
mount(<AccessGate area="platform" />);
