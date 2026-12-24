"""T36/T65: Go overlays only. No changes to the running checkout or a database."""
if __package__:
    from .mutate_go import detect
else:
    from mutate_go import detect


def main():
    for old, new, name in (
        ("l.route.Inventory == r.Inventory", "false", "Bindings"),
        ('r.FeeBasis != hedge.QuoteFee && r.Venue != "binance-fixture"', "false", "Bindings"),
        ("if err != nil || open {", "if err != nil && open {", "Locks/pending"),
        ("Available: b.Available", "Available: b.Frozen", "Locks/submitted"),
        ("if plan.ID == 0 || plan.Replay", "if plan.ID == 0", "Locks/replay"),
        ("if stock[i].Asset != \"\"", "if false", "Locks/duplicate"),
        ("if l.api.Key(k.ClientID) == k", "if l.api.Key(k.ClientID).Venue == k.Venue", "RecoveryBindings"),
        ("struct{ venue.OrderLookup }{l.api}", "l.api", "RecoveryBindings"),
        ("err != nil || o.Key != k", "err != nil", "RecoveryBindings"),
    ):
        detect("internal/bootstrap", "routing.go", old, new, "TestRouting" + name)
    detect("internal/adapters/postgres", "routing.go", "a.Account != b.Account", "false", "TestRoutingStockCommit")
    detect("internal/adapters/cex", "managed_loopback.go", "c, err := NewKrakenLoopback(cfg, seq)",
           'cfg.Batch = "different"\n\tc, err := NewKrakenLoopback(cfg, seq)', "TestManagedPrivateAliases")


if __name__ == "__main__":
    main()
