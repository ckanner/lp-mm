"""Run all Go mutations locally or verify eight complete CI parts."""
import os
import sys

if __package__:
    from . import mutate_go, mutate_routing, parts
else:
    import mutate_go
    import mutate_routing
    import parts

PARTS = ("first", "second", "third", "fourth", "fifth", "sixth", "seventh", "eighth")
# mutate_go and mutate_routing. Update only after reviewing the inventory.
EXPECTED = (3299, 11)


def registered(module):
    """Record the cases that module.main() would run, in the same order."""
    cases = []

    def record(package, file, old, new, test, *, suite=None):
        cases.append((package, file, old, new, test, suite))

    original, module.detect = module.detect, record
    try:
        module.main()
    finally:
        module.detect = original
    return cases


def plan(part):
    groups = [registered(module) for module in (mutate_go, mutate_routing)]
    actual = tuple(len(group) for group in groups)
    if actual != EXPECTED:
        raise ValueError(f"Go inventory changed: expected {EXPECTED}, got {actual}")
    cases = tuple(case for group in groups for case in group)
    if len(set(cases)) != len(cases):
        raise ValueError("duplicate Go mutations")
    return cases if part == "all" else parts.split(cases, PARTS, part)


def run(part):
    cases = plan(part)
    mutate_go.baseline(cases)
    seen = []
    for case in cases:
        mutate_go.detect(*case[:-1], suite=case[-1])
        seen.append(case)
    if tuple(seen) != cases:
        raise ValueError("incomplete Go mutations")
    if part != "all":
        parts.emit(part, seen)
    print(f"Go {part} | {len(seen)} mutations")


def main(args):
    if len(args) != 1:
        raise ValueError("expected an explicit Go check")
    if args[0] == "verify":
        work = {part: (plan(part),) for part in PARTS}
        parts.check(os.environ["GITHUB_SHA"], parts.collected(work), work)
        print(f"Go verified | {len(plan('all'))} mutations")
    else:
        run(args[0])


if __name__ == "__main__":
    main(sys.argv[1:])
