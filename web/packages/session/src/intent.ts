export type Subject = Readonly<{
  organization: string;
  principal: string;
  account: string;
}>;

// Never persist a bearer token, a price, an amount or a response. Only a lookup
// key, bound to the original legal entity, actor and beneficiary, may survive.
export function journal(subject: Subject) {
  const key = `lpmm:pending:${JSON.stringify([
    subject.organization,
    subject.principal,
    subject.account,
  ])}`;
  return {
    pending() {
      const id = sessionStorage.getItem(key);
      if (id !== null && !/^[A-Za-z0-9][A-Za-z0-9_-]{0,63}$/.test(id))
        throw new Error("原单编号损坏");
      return id;
    },
    reserve(clientOrderId: string) {
      if (sessionStorage.getItem(key) !== null) return false;
      sessionStorage.setItem(key, clientOrderId);
      return true;
    },
    release(clientOrderId: string) {
      if (sessionStorage.getItem(key) === clientOrderId) sessionStorage.removeItem(key);
    },
  };
}
