# T43 · Linux 隔离环境分机发布包

供[分机部署](README.md#分机部署到隔离测试网)使用。发布包不创建云资源、数据库或测试账户，也不授予外部交易权限。

## 构建

在受控的构建机使用 Python 3.12+ 和仓库锁版工具。先按[前端构建说明](../web/README.md)冻结安装依赖，在 `backend/` 执行 `go mod download` 准备模块缓存。依赖准备可能需要网络。构建时只用已安装的依赖和缓存。

```sh
git rev-parse HEAD
mise exec -- python3 -B deploy/release.py build artifacts/staging-amd64 --arch amd64
```

按实例 CPU 选择 `amd64` 或 `arm64`。指定一个不存在的新目录，避免覆盖历史包。构建取启动时的 Git HEAD，**不会纳入未提交的改动**。发包前核对输出的提交号与评审通过的候选版本。

在临时目录中构建，工具版本和前端工作区安装清单必须与锁版一致。请只用受控的冻结安装，清单比对不逐文件核验依赖内容。构建拒绝依赖根目录链接，pnpm 内部链接须相对且在复制后的 Web 快照内有效。Go 禁用 CGO、模块联网和本地路径写入。前端沿用正式入口、依赖边界和敏感材料检查。各包只装入指定文件，拦截常见 PEM 私钥标头，归档按文件名排序并固定时间、权限和属主。要验证可复现性，在相同构建环境另选输出目录再跑一遍，比较两份 `SHA256SUMS`。

三个站点全部构建后，先用同一套产物扫描互相核对，再打包。混入以下内容，构建即失败：

- 其他机构站点源码中独有的中文文字。
- 其他站点的接口地址，包括带路径、带查询串和 `https://主机/ops/v1/…` 这类完整 URL。钱包与机构端之间，单独出现接口前缀也拦截。平台与运营共用一份会话代码，因此各自产物里允许出现对方**不带路径**的前缀 `"/v1"` 或 `"/ops/v1"`，仅此一种写法。

**文字扫描查不出运行时才成形的地址**：由前缀变量加路径拼接、把前缀拆成几段、转义或百分号编码。这些由模块来源检查兜底，见 [build.mjs](../web/scripts/build.mjs)：打包进来的每个源文件都要在本站允许的范围内，对方的入口、业务包以及钱包与机构端各自的契约和会话代码都会被拒绝。两项检查都管不到直接写在本站源码、共享包或第三方依赖里的拼接地址，这类改动靠代码评审。各站点服务另外只转发本站前缀，其他站点的接口一律 404。

钱包包的 `site.json` 另带契约生成的逐路由正文上限，缺失或无效时拒绝打包和校验。平台 API 角色启动时须显式设置两个机构开关，见[运行手册](README.md#api-和任务)。

### 附件转换程序

amd64 的程序包另含 `page/`，运营 API 用它把客户附件画成图片：

| 文件 | 内容 |
|---|---|
| `lpmm-page` | 转换程序，内含 PDFium 的 WebAssembly 模块 |
| `code/…` | 该模块预编译的机器码，运行时不再编译 |
| `LICENSES.txt` | Go、各依赖与 PDFium 各组件的许可文本，含静态链接进模块的 libc++、libc++abi 与 compiler-rt，随包交付 |
| `SHA256SUMS` | 前三项的摘要，程序启动时核对 |

- **amd64 包只能在 linux/amd64 上构建。** 机器码只能由同架构的主机编译，在其他系统上构建即报错退出。arm64 包不含 `page/`，可在任意平台构建，其预览始终不可用。
- 打包与校验都核对 PDFium 模块的长度与 SHA256，取值写在 [release.py](release.py) 的 `MODULE_SIZE`、`MODULE_DIGEST`。升级 go-pdfium 时须一并更新这两项和 `backend/cmd/lpmm-page/licenses/`，来源不明的模块不出包。
- **每月核对一次** [PDFium](https://pdfium.googlesource.com/pdfium/) 与 [go-pdfium](https://github.com/klippa-app/go-pdfium) 的安全更新（待运维确认）。`govulncheck` 不覆盖 PDFium 本体。

## 校验与分发

将最后一行的 `SHA256SUMS=` 后 64 位摘要连同提交号、架构存入独立可信的构建记录。校验机用可信版本的脚本执行下列命令，`RELEASE_DIGEST` 取自该记录。只从下载目录读取一个新算的摘要不能证明来源。

```sh
python3 -B deploy/release.py verify artifacts/staging-amd64 --digest "$RELEASE_DIGEST"
```

确认校验通过和 `release.json` 的版本信息后，按角色分发所需包。在每台机器的全新目录单独解包，按[运行手册](README.md#api-和任务)配置独立证书、私有运行目录和数据库连接。

| 包 | 接收方和运行要求 |
|---|---|
| `lpmm-linux-amd64.tar` 或 `lpmm-linux-arm64.tar` | 含可执行文件 `lpmm`，amd64 另含 `page/`。维护、平台 API、运营 API 和单个 worker 分别指定角色。数据库服务单独部署 |
| `platform.tar` | 平台 Web 服务独占。用锁版 Node.js 执行 `node site.mjs platform` |
| `ops.tar` | 仅分发至运营内网站点。用锁版 Node.js 执行 `node site.mjs ops` |
| `wallet.tar` | 钱包 Web 服务独占。用锁版 Node.js 执行 `node site.mjs wallet`。业务接口尚未开放，只用于私有预览 |

运行机无需安装 mise、pnpm 或 Go。网页服务只公开应用入口与清单内静态资源。不得把解包目录作为公开文件目录。配置和凭据由所在环境单独注入。切换版本前另验主库兼容性、恢复和未决单，不能通过重放初始化来回退。程序只接受与自身迁移完全一致的库，换回旧包不等于回滚，见[升级与回滚](seoul/README.md#升级与回滚)。

## 离线验收

`python3 -B -m unittest discover -s tests -p test_staging_release.py` 核对站点隔离、文件篡改、锁文件不符、归档可复现性、摘要替换和失败后不出包。实际分机环境还要按[验收和故障恢复](README.md#验收和故障恢复)核对服务启动、主库连接、停发及恢复。
