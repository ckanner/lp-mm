"""Generate the v1 messages in a clean directory. With no argument, check for drift."""
from argparse import ArgumentParser
from hashlib import sha256
import json
from pathlib import Path
import re
from shutil import copyfile
import subprocess
import tempfile

ROOT = Path(__file__).resolve().parents[1]
IDL = ROOT / "contracts"
GO = ROOT / "backend"
WEB = ROOT / "web/packages/contracts"
PLUGIN = ROOT / "web/node_modules/.bin/protoc-gen-es"
HZ = "github.com/cloudwego/hertz/cmd/hz@v0.9.8"
MODULE = "github.com/ckanner/lp-mm/backend"
# Each group: descriptor, messages, service, whether it is the public wallet face.
GROUPS = (
    ("v1.pb", "trading.proto", "routes.proto", False),
    ("wallet.pb", "wallet.proto", "wallet_routes.proto", True),
)
VERBS = ("get", "post", "put", "delete")
WALLET_PREFIXES = ("/wallet/v1/", "/webhooks/v1/")
RPC = re.compile(r'rpc\s+(\w+)\s*\(\s*(\w+)\s*\)\s*returns\s*\(\s*\w+\s*\)\s*'
                 r'\{\s*option\s*\(api\.(\w+)\)\s*=\s*"([^"]*)"\s*;\s*\}')
# Comment above an rpc -> the generated route list it joins.
ANNOTATIONS = {"@upload": "upload", "@csv": "csv", "@scope recovery": "recovery"}
SCALARS = {"string", "bool", "uint32", "uint64", "int32", "int64"}
ROUTE_PATH = re.compile(r"(?:/:?[A-Za-z0-9_-]+)+")
SPECS = (
    ("Brand", "brand.json"),
    ("WalletValues", "wallet-values.json"),
    ("KycFields", "kyc-fields.json"),
    ("WalletFormats", "wallet-formats.json"),
    ("Countries", "countries.json"),
    ("ZhCN", "i18n/zh-CN.json"),
    ("EnUS", "i18n/en-US.json"),
)


def output(*args, cwd=ROOT):
    return subprocess.check_output(args, text=True, cwd=cwd).strip()


def check_versions():
    for command, expected in (
        (["hz", "--version"], "hz version v0.9.8"),
        (["protoc", "--version"], "libprotoc 37.0"),
        (["protoc-gen-go", "--version"], "protoc-gen-go v1.36.12"),
        ([PLUGIN, "--version"], "protoc-gen-es v2.17.0"),
    ):
        actual = output(*command)
        if actual != expected:
            raise SystemExit(f"{command[0]} expected {expected}, got {actual}")


def declared_routes(text, wallet):
    """Return {rpc: (VERB, path)}, {rpc: request} and the annotated names, or fail closed."""
    # A block comment could hide a declaration from this line based grammar.
    if "/*" in text:
        raise SystemExit("路由契约不接受块注释")
    routes, requests, taken, pending = {}, {}, set(), []
    marks = {name: set() for name in ANNOTATIONS.values()}
    for line in text.splitlines():
        code = line.strip()
        if code.startswith("//"):
            note = re.match(r"//\s*(@\w+(?:\s+recovery\b)?)", code)
            if note:
                if note[1] not in ANNOTATIONS:
                    raise SystemExit(f"未知的路由标注: {note[1]}")
                pending.append(note[1])
            continue
        code = re.sub(r"\s//.*$", "", code)
        if not re.search(r"\brpc\b", code):
            if pending and code:
                raise SystemExit(f"{pending[0]} 必须紧邻它标注的 rpc")
            continue
        row = RPC.fullmatch(code)
        if not row:
            raise SystemExit(f"rpc 须单行声明且带一个 HTTP 注解: {code}")
        name, request, verb, path = row.groups()
        if verb not in VERBS:
            raise SystemExit(f"未知的 HTTP 动词: {verb}")
        if not ROUTE_PATH.fullmatch(path):
            raise SystemExit(f"路径写法不合法: {path}")
        if wallet and not path.startswith(WALLET_PREFIXES):
            raise SystemExit(f"钱包路由必须以 /wallet/v1/ 或 /webhooks/v1/ 开头: {path}")
        if not wallet and path.split("/")[1] in ("wallet", "webhooks"):
            raise SystemExit(f"机构路由不得使用钱包或回调前缀: {path}")
        # Parameter names do not separate two routes on the wire.
        key = (verb, re.sub(r":[^/]+", ":", path))
        if name in routes or key in taken:
            raise SystemExit(f"重复的路由或方法名: {name} {verb.upper()} {path}")
        for note in pending:
            allowed = {"@upload": verb == "put", "@csv": verb == "get"}.get(note, True)
            if not allowed or not path.startswith("/wallet/v1/"):
                raise SystemExit(f"{note} 只允许 /wallet/v1/ 下的对应动词 (@upload 为 PUT，@csv 为 GET): {path}")
            marks[ANNOTATIONS[note]].add(name)
        pending = []
        taken.add(key)
        routes[name] = (verb.upper(), path)
        requests[name] = request
    if pending or not routes:
        raise SystemExit("路由契约为空或标注没有对应的 rpc")
    return routes, requests, marks


def proto_messages(text):
    """Return {message: {jsonName: is_scalar}} for one IDL file, however it is wrapped."""
    messages, scopes, pending = {}, [], ""
    for token in re.split(r"([{};])", re.sub(r"//[^\n]*", "", text)):
        if token == "{":
            head = re.fullmatch(r"message\s+(\w+)", pending.strip())
            if head:
                scopes.append(messages.setdefault(head[1], {}))
            else:
                # A oneof belongs to its message; a service or rpc body to none.
                scopes.append(scopes[-1] if scopes and pending.strip().startswith("oneof") else None)
        elif token == "}":
            scopes.pop()
        elif token == ";" and scopes and scopes[-1] is not None:
            field = re.fullmatch(r"(repeated\s+|optional\s+)?(map\s*<[^>]*>|[\w.]+)\s+(\w+)\s*=\s*\d+",
                                 pending.strip())
            if field:
                label, kind, name = field.groups()
                first, *rest = name.split("_")
                json_name = first + "".join(part[:1].upper() + part[1:] for part in rest)
                scopes[-1][json_name] = not (label or "").startswith("repeated") and kind in SCALARS
        pending = "" if token in "{};" else token
    return messages


def check_params(routes, requests, messages):
    for name, (verb, path) in routes.items():
        fields = messages.get(requests[name])
        if fields is None:
            raise SystemExit(f"{name} 的请求消息未定义: {requests[name]}")
        params = re.findall(r":([^/]+)", path)
        if len(set(params)) != len(params) or not all(fields.get(p) for p in params):
            raise SystemExit(f"{name} 的路径参数须是请求消息的标量 json 字段: {path}")
        # Without a body, everything else has to travel as a query parameter.
        if verb in ("GET", "DELETE") and not all(fields.values()):
            raise SystemExit(f"{name} 的请求含无法放进查询串的字段: {requests[name]}")


def router_routes(src):
    # Resolve only the simple group grammar emitted by the pinned hz. Fail closed
    # on a generator change instead of installing its sample handlers.
    groups = {"r": ""}
    methods = {}
    for line in src.splitlines():
        group = re.search(r'(\w+) := (\w+)\.Group\("([^"]+)"', line)
        if group:
            key, parent, path = group.groups()
            groups[key] = groups[parent].rstrip("/") + path
        row = re.search(r'(\w+)\.(GET|POST|PUT|DELETE)\("([^"]+)", append\(.+?, \w+\.(\w+)\)', line)
        if row:
            parent, verb, path, name = row.groups()
            if name in methods:
                raise SystemExit(f"Hertz router registers {name} twice")
            methods[name] = (verb, groups[parent].rstrip("/") + path)
    return methods


def body_limit(name, requests, marks, limits):
    return int(limits["upload"] if name in marks["upload"] else limits.get(requests[name], limits["default"]))


def query_names(routes, requests, messages, marks):
    """What a wallet request says in its address: without a JSON body, all that is not in the path."""
    table = {}
    for name, (verb, path) in sorted(routes.items()):
        if path.startswith("/wallet/v1/") and (verb in ("GET", "DELETE") or name in marks["upload"]):
            names = [field for field in messages[requests[name]] if field not in re.findall(r":([^/]+)", path)]
            if names:
                table[name] = names
    return table


def route_source(package, router, declared, wallet=None):
    """wallet carries (requests, marks, limits, queries) for the public face only."""
    if router != declared:
        raise SystemExit(f"Hertz router does not match the {package} contract")
    lines = ["// Code generated by scripts/contracts.py from hz v0.9.8. DO NOT EDIT.",
             f"package {package}", "", "const ("]
    for name, (verb, path) in sorted(router.items()):
        lines.extend([f'{name}Method = "{verb}"', f'{name}Path = "{path}"'])
    lines.append(")")
    if wallet:
        requests, marks, limits, queries = wallet
        key = lambda name: f'{name}Method + " " + {name}Path'  # noqa: E731
        lines.extend(["", "// BodyLimits bounds every request body, keyed by method and path.",
                      "var BodyLimits = map[string]int{"])
        for name in sorted(router):
            lines.append(f"{key(name)}: {body_limit(name, requests, marks, limits)},")
        lines.append("}")
        lines.extend(["", "// Queries are the only query parameters of each route. The others take none.",
                      "var Queries = map[string][]string{"])
        lines.extend(f"{key(name)}: {{{', '.join(json.dumps(field) for field in queries[name])}}}," for name in sorted(queries))
        lines.append("}")
        for symbol, mark, note in (
                ("UploadRoutes", "upload", "read a raw file body"),
                ("RecoveryRoutes", "recovery", "accept a RECOVERY scope session"),
                ("CSVRoutes", "csv", "reply with text/csv")):
            lines.extend(["", f"// {symbol} are the only routes that {note}.", f"var {symbol} = []string{{"])
            lines.extend(key(name) + "," for name in sorted(marks[mark]))
            lines.append("}")
    return "\n".join(lines) + "\n"


def limit_table(routes, wallet):
    """The same rows for the pages and the site, which is packaged without the Go module."""
    requests, marks, limits, queries = wallet
    table = {f"{verb} {path}": body_limit(name, requests, marks, limits)
             for name, (verb, path) in sorted(routes.items()) if path.startswith("/wallet/v1/")}
    asked = {" ".join(routes[name]): names for name, names in sorted(queries.items())}
    return (f"export const bodyLimits = {json.dumps(table, indent=2)} as const;\n"
            f"export const queries = {json.dumps(asked, indent=2)} as const;\n")


def gofmt(source):
    return subprocess.check_output(["gofmt"], input=source.encode())


def spec_sources(root):
    """Embed the shared JSON byte for byte; go:embed cannot leave the module."""
    texts = {}
    for symbol, file in SPECS:
        text = (root / file).read_text(encoding="utf-8")
        json.loads(text, object_pairs_hook=unique_keys)
        texts[symbol] = text
    header = "// Code generated by scripts/contracts.py. DO NOT EDIT."
    go = [header, "package walletspec", "", "// The shared wallet JSON, unchanged.", "const ("]
    # A JSON string literal is also a valid Go string literal.
    go.extend(f"{symbol} = {json.dumps(text, ensure_ascii=False)}" for symbol, text in texts.items())
    go.append(")")
    # What a customer has submitted is read by the table of its own version. Only the staff do that.
    old = [path.read_text(encoding="utf-8") for path in sorted((root / "kyc-archive").glob("*.json"))]
    known = [json.loads(text, object_pairs_hook=unique_keys)["version"] for text in (*old, texts["KycFields"])]
    if sorted(known) != list(range(min(known), max(known) + 1)) or known[-1] != max(known):
        raise SystemExit(f"字段表版本缺失或重复: {known}")
    # How the staff go through an application. The pages of the customers do not get it.
    review = (root / "kyc-review.json").read_text(encoding="utf-8")
    json.loads(review, object_pairs_hook=unique_keys)
    go.extend(("", "// KycReview is what the staff confirm, and which answers they see together.", f"const KycReview = {json.dumps(review, ensure_ascii=False)}"))
    go.extend(("", "// KycArchive holds the earlier versions of KycFields.", "var KycArchive = []string{"))
    go.extend(json.dumps(text, ensure_ascii=False) + "," for text in old)
    go.append("}")
    ts = [header]
    for symbol, text in texts.items():
        ts.append(f"export const {symbol[0].lower() + symbol[1:]} = {text.strip()} as const;")
    return "\n".join(go) + "\n", "\n".join(ts) + "\n"


def unique_keys(pairs):
    result = dict(pairs)
    if len(result) != len(pairs):
        raise SystemExit(f"共享 JSON 存在重复键: {[key for key, _ in pairs]}")
    return result


def hertz_router(work, src, idl):
    out = work / ("hz-" + idl)
    out.mkdir()
    output("hz", "new", "--mod", MODULE, "--idl", src / idl, "-I", src, "--pb_camel_json_tag", cwd=out)
    routers = [f for f in (out / "biz/router").rglob("*.go") if f.name not in ("register.go", "middleware.go")]
    if len(routers) != 1:
        raise SystemExit(f"Expected one Hertz router for {idl}, got {len(routers)}")
    return router_routes(routers[0].read_text())


def generate(work):
    tools = json.loads(output("go", "mod", "download", "-json", HZ))
    api = Path(tools["Dir"]) / "protobuf/api/api.proto"
    src = work / "idl"
    src.mkdir()
    for _, messages, service, _ in GROUPS:
        for name in (messages, service):
            copyfile(IDL / name, src / name)
    copyfile(api, src / "api.proto")
    limits = {**json.loads((IDL / "wallet-formats.json").read_text(encoding="utf-8"))["limits"],
              "upload": json.loads((IDL / "kyc-fields.json").read_text(encoding="utf-8"))["upload"]["maxBytes"]}
    go_files, ts_files, descriptors = {}, {}, {}
    for descriptor, messages, service, wallet in GROUPS:
        stem = messages.removesuffix(".proto")
        output("protoc", "-I", src, "--go_out=" + str(work), "--go_opt=paths=source_relative",
               "--plugin=protoc-gen-es=" + str(PLUGIN), "--es_out=" + str(work), "--es_opt=target=ts",
               src / messages)
        output("protoc", "-I", src, "--descriptor_set_out=" + str(work / descriptor),
               "--include_imports", src / service)
        declared, requests, marks = declared_routes((IDL / service).read_text(encoding="utf-8"), wallet)
        shapes = proto_messages((IDL / messages).read_text(encoding="utf-8"))
        check_params(declared, requests, shapes)
        router = hertz_router(work, src, service)
        if wallet:
            path, package = "internal/gen/walletroutes/wallet.go", "walletroutes"
            face = requests, marks, limits, query_names(declared, requests, shapes, marks)
            source = route_source(package, router, declared, face)
            table = limit_table(router, face)
        else:
            path, package = "internal/gen/routes/platform.go", "routes"
            source = route_source(package, router, declared)
        go_files[f"internal/gen/{stem}/{stem}.pb.go"] = (work / f"{stem}.pb.go").read_bytes()
        go_files[path] = gofmt(source)
        # Normalize the generator’s extra blank line at EOF for git diff --check.
        ts_files[f"gen/{stem}_pb.ts"] = (work / f"{stem}_pb.ts").read_bytes().rstrip(b"\n") + b"\n"
        descriptors[IDL / descriptor] = (work / descriptor).read_bytes()
    spec_go, spec_ts = spec_sources(IDL)
    go_files["internal/gen/walletspec/spec.go"] = gofmt(spec_go)
    ts_files["gen/wallet_spec.ts"] = (spec_ts + table).encode()
    manifest = "".join(f"{sha256(data).hexdigest()}  {path}\n" for path, data in sorted(go_files.items()))
    hashes = {path: sha256(data).hexdigest() for path, data in sorted(ts_files.items())}
    return {
        **descriptors,
        GO / "internal/gen.sha256": manifest.encode(),
        WEB / "generation.json": (json.dumps(hashes, indent=2) + "\n").encode(),
        **{GO / path: data for path, data in go_files.items()},
        **{WEB / path: data for path, data in ts_files.items()},
    }


def main():
    parser = ArgumentParser(description=__doc__)
    parser.add_argument("--write", action="store_true")
    opts = parser.parse_args()
    check_versions()
    with tempfile.TemporaryDirectory() as tmp:
        desired = generate(Path(tmp).resolve())
    bases = [GO / "internal/gen" / name for name in ("trading", "routes", "wallet", "walletroutes", "walletspec")]
    for base in (*bases, WEB / "gen"):
        for file in base.rglob("*"):
            if file.is_symlink() or (file.is_file() and file not in desired):
                raise SystemExit(f"Unexpected file {file.relative_to(ROOT)}")
    for file, data in desired.items():
        if opts.write:
            file.parent.mkdir(parents=True, exist_ok=True)
            file.write_bytes(data)
        elif not file.is_file() or file.read_bytes() != data:
            raise SystemExit(f"Stale output {file.relative_to(ROOT)}. Run scripts/contracts.py --write")
    print("Verified message schemas, descriptors, Hertz routes and both generated trees.")


if __name__ == "__main__":
    main()
