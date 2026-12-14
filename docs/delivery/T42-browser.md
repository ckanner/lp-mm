# T42 · 两套浏览器作业的依赖与复核

[质量工作流](../../.github/workflows/quality.yml)在 Ubuntu 24.04 x64 分开验证前端交互和后端联调。验收时先看浏览器是否真正启动，再看逐项结果与运行提交。

| 作业 | 安装 | 用例与取证 |
|---|---|---|
| `web` | `--only-shell` | 用 [Playwright](../../web/package.json) 锁定的 Chromium headless shell，检查两站生产构建、多尺寸和键盘路径。查 `web/artifacts/browser/results.json` 的通过、跳过、重试和失败数 |
| `connected` | `--no-shell` | 完整 Chromium 放入独立临时目录。[真实浏览器、双 HTTPS 站点和隔离主库](../../scripts/check_connected.sh)核对交易、额度、交收和运营操作。单独核验[进程演练](../../scripts/ci_materials.sh)，只归档[脱敏汇总](../../scripts/ci_connected_summary.py) |

## 首次失败保留

- [PR #99 的 web](https://github.com/ckanner/lp-mm/actions/runs/49187612954/job/151314934361) 在前端检查之后、浏览器下载之前失败。
- [PR #101 早期版本的 connected](https://github.com/ckanner/lp-mm/actions/runs/49183855432/job/151302794272) 也在安装依赖时失败。该提交已被更新，不能用旧版重试代替当前版本的联调。

两次均为 `apt-get update` 访问 `packages.microsoft.com/ubuntu/24.04/prod` 返回 HTTP 403，安装器退出 100。此处没有浏览器用例结果。原失败保留，旧任务重试和新安装流程分别记录。

[PR #104 第一版的 web](https://github.com/ckanner/lp-mm/actions/runs/49193298650/job/151333316064) 已完成 APT 更新和安装。随后 Python 启动 `pnpm` 报 `OSError: [Errno 8] Exec format error`，未进入浏览器验收。修订版直接由锁版 Node 运行项目安装的 Playwright CLI，仍验证系统依赖并区分两种浏览器。

## 安装与复测

[安装脚本](../../scripts/ci_chromium.py)仅供上述两个 Linux 作业使用。按[托管运行器](https://github.com/actions/runner-images/blob/main/images/ubuntu/scripts/build/configure-apt.sh)自带的 `ubuntu.sources` 取得镜像、发行套件和签名信息。只对这两条 [APT 命令](https://manpages.debian.org/bookworm/apt/apt-get.8.en.html)指定来源，保留其他索引。缺源、更新失败或安装失败均中止，不重写全局源或签名配置。

1. 先用 `sudo -n apt-get` 安装当前 Playwright 1.66.0 在 `ubuntu24.04-x64` 的 `tools` 12 项和 `chromium` 21 项。保留中文字体、图形和音频支持。升级时同步对照锁版包的这两组清单。
2. 回到普通用户，在 `web/` 执行 `node node_modules/@playwright/test/cli.js install-deps --dry-run chromium` 复核依赖，再按作业下载对应浏览器。参照 [Playwright 浏览器安装说明](https://playwright.dev/docs/browsers#install-system-dependencies)。两项检查都须通过。
3. [离线测试](../../tests/test_ci_chromium.py)核对参数、目录、锁版、缺源和四个步骤失败时的退出顺序，不调用系统安装器。实际依赖解析、两种浏览器的下载与完整业务验收分别以该提交的 GitHub 作业为准。macOS 复测另见 [T02](./T02.md)。
