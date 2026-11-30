<div align="center">

# Research-Agent · 科研智能工作台

**本地优先、证据可溯源、自带模型的全链路学术科研 Web 工作台**

<p>
  <strong>简体中文</strong> · <a href="./README.en.md">English</a>
</p>

<p>
  <img alt="Go 1.27+" src="https://img.shields.io/badge/Go-1.27+-00ADD8?style=flat-square&logo=go&logoColor=white" />
  <img alt="React 19" src="https://img.shields.io/badge/React-19-61DAFB?style=flat-square&logo=react&logoColor=black" />
  <img alt="Vite 8" src="https://img.shields.io/badge/Vite-8-646CFF?style=flat-square&logo=vite&logoColor=white" />
  <img alt="SQLite WAL v68" src="https://img.shields.io/badge/SQLite-WAL%20v68-003B57?style=flat-square&logo=sqlite&logoColor=white" />
  <img alt="Local-First" src="https://img.shields.io/badge/Architecture-Local--First%20Single%20Binary-9B4F1F?style=flat-square" />
  <img alt="BYO Model" src="https://img.shields.io/badge/Models-BYO%20OpenAI--Compatible-2E7D32?style=flat-square" />
</p>

<p>
  <a href="#核心亮点">核心亮点</a> ·
  <a href="#界面预览">界面预览</a> ·
  <a href="#功能全景">功能全景</a> ·
  <a href="#快速开始">快速开始</a> ·
  <a href="#环境变量配置">环境变量配置</a> ·
  <a href="#备份与运维">备份与运维</a> ·
  <a href="./docs/acceptance.md">验收台账</a>
</p>

</div>

---

**Research-Agent（研究工作台）** 是一款面向高校研究者、硕博研究生、实验室工程师与学科竞赛团队设计的**本地优先（Local-First）科研 Web 工作台**。程序可将完整前端界面与 PDF.js 渲染资源打包为单一可执行文件（约 23 MiB），所有项目稿件、文献书目、实验数据、统计报告与版本历史均以 SQLite（WAL，Schema v68）与内容寻址对象库（SHA-256）保存在本机，支持离线浏览、断点续跑与一致性归档备份。

> **设计原则**：只接入用户自行配置的 OpenAI 兼容模型服务（自带模型，凭据仅从运行环境读取，不落盘、不回显，不含任何平台计费、充值、额度或账单逻辑）；严守项目隔离、原件 SHA-256 校验、乐观并发版本保护与请求幂等。

---

## 界面预览

<table>
  <tr>
    <td width="50%">
      <img src="./docs/assets/workbench-home-light.png" alt="首页与 21 种科研模板画廊（浅色模式）" />
      <p align="center"><sub><strong>首页与 21 种模板分类画廊</strong> · 纯白画布 + 微灰侧栏 + 三种建项方式</sub></p>
    </td>
    <td width="50%">
      <img src="./docs/assets/workbench-project-copilot.png" alt="三栏项目工作台与右侧 AI 协同分栏" />
      <p align="center"><sub><strong>三栏分域工作台</strong> · 8 大业务分区标签 + 右侧常驻 AI 科研协同分栏</sub></p>
    </td>
  </tr>
  <tr>
    <td width="50%">
      <img src="./docs/assets/workbench-manuscript-dark.png" alt="曜石深色模式与稿件工作区" />
      <p align="center"><sub><strong>曜石深色模式</strong> · 稿件与排版工作区、版本恢复与编辑历史</sub></p>
    </td>
    <td width="50%">
      <img src="./docs/assets/workbench-system-components.png" alt="系统配置与 6 项本机外部组件全绿探针" />
      <p align="center"><sub><strong>环境与系统配置</strong> · 6 项外部组件一键就绪探测（PDF / Word / XeLaTeX / WPS）</sub></p>
    </td>
  </tr>
</table>

---

## 核心亮点

- **三栏现代工作台体验**：参考 Linear / Notion / Cursor 空间范式——左侧可折叠项目与系统导航栏、顶部精简面包屑与通知中心、项目内 **8 大分域标签页**（总览与记忆 / 自动工作流 / 稿件与排版 / 资料与文献 / 实验与市调 / 图表与成果 / 对话协同 / 项目设置）以及桌面端可随时开关的**右侧常驻 AI 科研协同分栏**。完整支持**浅色 / 曜石深色 / 跟随系统**与 **简体中文 / English** 双语即时切换。
- **21 种科研模板与 17 条有序工作流**：覆盖自由研究、科研全流程、研究选题、开题报告、文献综述、论文写作、中文论文、人文社科论文、学位论文、已有材料成稿、课程论文、课程报告、实验计划、市场调查、互动问卷、数学建模竞赛（内置 **22 项 2026 公开赛事规格**与中英文交付提醒）、大数据竞赛、软件著作权材料、专利技术交底、多轮审稿与工程项目。
- **端到端可溯源证据链**：所有上传资料、稿件版本、DOI 文献、PDF 页内选文、Word 选文、配对统计报告与工作流产物均绑定唯一 `versionId` 与 **SHA-256 原件指纹**；当上游 CSV 或 PDF 换版时，研究记忆面板与分阶段稿件检查自动标出受影响论点与数字差异。
- **纯 Go 高精度市调与科研统计引擎**：无需外部依赖即可在本地完成描述统计、交叉表、加权均值、Cronbach α（含加权）、一元/多元线性回归与 WLS、效度 KMO/Bartlett 与 Varimax EFA、Kano、PSM 价格敏感度、联合分析、基础 CFA、结构方程路径模型 SEM 及协方差拟合优度（χ²/df、CFI、TLI、RMSEA、SRMR）与 Cochran 样本量计划（全部对标 NumPy/SciPy 1e-4 基准）。
- **真排版与多轨交付**：支持 Markdown + KaTeX 实时预览、4 种学术 Word 版式预设与学校/期刊 `.docx` 模板跨 Run 占位替换、WPS COM / LibreOffice DOCX 真分页 PDF.js 预览、4 种学术 LaTeX 预设与受限 `xelatex` 编译（强制 `-no-shell-escape`，编译失败返回精确 Markdown 行号诊断并保留上次成功编译 PDF）。
- **单文件离线部署与高可靠恢复**：内嵌前端与 PDF.js 资源的单文件可执行包约 **22.5 MiB**，冷启动 P95 **218 ms**，静置内存 **16.5 MiB**；支持 SQLite `VACUUM INTO` 一致性工作区备份、单项目归档 ZIP 导出/导入，以及远程配对计算节点断线自动重连恢复。

---

## 功能全景

| 模块域 | 核心能力 |
| --- | --- |
| **项目管理与记忆** | 模板建项 / 对话草拟 / 归档 ZIP 导入；显示名与研究题目独立修订；归档/恢复与影响预览安全删除；研究记忆面板（研究简报、文献/实验/脚本结构化记录、证据来源链、换版受影响论点与缺证据提醒）；项目事件流（JSON + SSE `Last-Event-ID` 游标续读）。 |
| **对话协同与任务卡** | 五档协作模式（仅问答 / 建议任务确认 / 全部任务确认 / 整步确认 / 自动推进）；单轮最多引用 4 份文本/Word/PDF 选区或 4 份稿件选区；函数调用生成研究计划、局部改稿、稿件检查与工作流区间任务卡；项目级纯技术运行上限（`max_model_runs` / `max_output_tokens`）。 |
| **自动工作流** | 17 种模板化多步流程，支持起始方式选择、自定义步骤顺序（硬依赖校验）、跳过可选步、检查点跨重启确认、单步失败重试预算（1–5 次）、区间续跑、单步重跑（自动标脏下游并保留旧成果下载）、已有 Markdown 人工验收与 `evidenceTaskIds` 实验证据衔接。 |
| **稿件编写与三类审查** | UTF-8 文本/Markdown/CSV/HTML 编辑器（四档字号缩放、整项目路径检索、并发冲突 `409` 保护草稿、逐行版本差异对照、整段批量版本恢复与恢复前快照、独立持久化编辑历史逐项撤销）；三类独立审查：**分阶段确定性检查**（含配对指标数字交叉核对与行号跳转）、**独立模拟评审**（含定向修订与自动复查）及**多轮自动审稿**。 |
| **资料库与文献核验** | 64 MiB 原件上传与同名多版本；PDF.js 分页/旋转/选文预览；Word 分段节选与 DOCX 真分页预览；CSV/TSV 前 50 行个人敏感信息（手机号/身份证/邮箱/银行卡）自动脱敏预览与上下文脱敏；ZIP/TAR.GZ（防路径穿越）与代码/LaTeX 行号预览；Crossref 检索、DOI 核验、摘要 JATS 清洗、开放获取链接与 BibTeX 导出。 |
| **科研计算与市调统计** | 高精度十进制配对指标对比（含目录 CSV 导入、原始行号计算证据、散点/柱状/折线三类 SVG）；远程配对计算节点（`research-compute` 异步提交、断线重连、按需分项取回与停止恢复）；受限本机 Python 脚本沙箱（`-I -B`、禁用 `socket`、有界日志、SHA-256 校验发布）；互动问卷发布与跳题分支；`.csv`/`.xlsx`/`.xls`/`.sav` 市调统计套件。 |
| **图表、多模态与专项工具** | 交互式流程图画布（SVG / 1920×1280 PNG / 矢量 PDF）；HTML 沙箱可编辑图；自带视觉模型图片复查与自带生图模型异步生图/原规格重绘；软件著作权登记材料包与分页鉴别材料 PDF；专利交底书含嵌入式附图 Word 导出；多文件静态工程隔离预览；跨来源统一 ZIP 打包（最多 24 项 / 32 MiB）。 |
| **运维与通知** | 顶栏站内通知中心（跨重启保留、分页标已读、一键直达原任务/工作流/评审）、当前标签页桌面通知、可选 Service Worker + Web Push 后台推送订阅；6 项本机组件健康探针；工作区用量统计、缓存清理、一致性 ZIP 备份与独立目录恢复。 |

---

## 系统架构

```mermaid
flowchart LR
    Browser["Web 三栏工作台 (React 19 + Vite 8 + PDF.js)"] -->|HTTP / SSE / Range| Server["单文件 Go 服务 (cmd/research-agent)"]
    Server --> DB["SQLite WAL (Schema v68) + SHA-256 对象库"]
    Server -->|环境变量按需启用| LocalTools["本机外部组件\npython-docx · xlrd/pyreadstat · Python(-I -B)\nXeLaTeX(-no-shell-escape) · WPS/LibreOffice · TTF"]
    Server -->|HTTPS + Bearer| Compute["独立配对计算节点\n(cmd/research-compute)"]
    Server -->|HTTPS + Bearer| Models["用户自带 OpenAI 兼容模型\n对话 · 工作流 · 审稿 · 改稿 · 视觉 · 生图"]
    Server -->|HTTPS| Crossref["Crossref 公共元数据 API"]
```

---

## 快速开始

### 环境要求

- **Go** `1.27+`
- **Node.js** `22.13+` 或 `24+`
- **pnpm** `10.30.3+`

### 1. 构建单文件内嵌生产包并启动（推荐）

```powershell
# 1. 安装前端依赖并构建生产静态资源
pnpm --dir web install --frozen-lockfile
pnpm --dir web run typecheck
pnpm --dir web run build

# 2. 编译内嵌全部前端与 PDF.js 资源的单可执行文件
go build -tags embedweb -trimpath -ldflags "-s -w" -o ./dist/research-agent.exe ./cmd/research-agent

# 3. 启动工作台（默认仅监听本机回环地址，数据存于 ./data）
./dist/research-agent.exe --listen 127.0.0.1:8080 --data-dir ./data
```

启动后在浏览器访问 **<http://127.0.0.1:8080>** 即可使用。该内嵌可执行文件可单独复制到任意目录运行，无需携带 `web/dist`。

> Linux / macOS 将输出文件名改为 `./dist/research-agent` 即可。

### 2. 开发模式热重载

```powershell
# 终端 1：启动 Go 后端（省略 -tags embedweb，默认读取 web/dist）
go run ./cmd/research-agent --listen 127.0.0.1:8080 --data-dir ./data

# 终端 2：启动 Vite 前端开发服务器
pnpm --dir web run dev
```

---

## 环境变量配置

工作台遵循**配置与数据分离**原则：所有模型凭据、外部组件路径与推送密钥均通过进程环境变量注入，绝不写入数据库、备份包、源码或日志。

### A. 用户自带模型（OpenAI 兼容接口）

| 环境变量 | 说明 | 示例 |
| --- | --- | --- |
| `RESEARCH_MODEL_BASE_URL` | 模型服务基地址（须 HTTPS 或本机回环 HTTP） | `https://api.example.com/v1` |
| `RESEARCH_MODEL_API_KEY` | 模型服务访问凭据（仅内存使用，严禁提交入库） | `YOUR_API_KEY` |
| `RESEARCH_MODEL_NAME` | 默认全局模型名称（支持流式 Chat Completions） | `gpt-6.2-sol` |
| `RESEARCH_MODEL_REASONING_EFFORT` | 可选推理强度档位（如 `low` / `medium` / `high` / `max`） | `max` |
| `RESEARCH_CONVERSATION_MODEL_NAME` / `..._REASONING_EFFORT` | 对话备选模型及推理档位 | — |
| `RESEARCH_WORKFLOW_MODEL_NAME` / `..._REASONING_EFFORT` | 工作流备选模型及推理档位 | — |
| `RESEARCH_WORKFLOW_MODEL_TEMPLATES` | 默认预选工作流备选模型的模板 ID（逗号分隔） | `experiment,paper` |
| `RESEARCH_REVIEW_MODEL_NAME` / `..._REASONING_EFFORT` | 模拟评审与多轮审稿专用模型 | — |
| `RESEARCH_EDIT_MODEL_NAME` / `..._REASONING_EFFORT` | 选区改稿、对话改稿与定向修订专用模型 | — |
| `RESEARCH_VISION_MODEL_NAME` / `..._REASONING_EFFORT` | 视觉识别与科研图片复查专用模型 | `gpt-6.2-sol` |
| `RESEARCH_IMAGE_MODEL_NAME` / `RESEARCH_IMAGE_MODEL_QUALITY` | 科研配图生成模型及质量档（默认 `auto`） | `gpt-image-2.6-sunburst` |

### B. 本机可选外部组件（按需启用）

| 环境变量 | 解锁能力 | 依赖要求 |
| --- | --- | --- |
| `RESEARCH_WORD_PYTHON` | Word 版式预设、学校 `.docx` 模板占位映射与专利附图 Word 导出 | 安装 [requirements.txt](./internal/wordexport/requirements.txt)（`python-docx`，附图另需 `Pillow`） |
| `RESEARCH_SURVEY_PYTHON` | 市调 `.xls`（旧版 Excel）与 `.sav`（SPSS）隔离转换导入（未设时回退 `RESEARCH_SCRIPT_PYTHON`） | Python 环境含 `xlrd` / `pyreadstat` |
| `RESEARCH_SCRIPT_PYTHON` | 受限本机 Python 脚本沙箱执行（强制 `-I -B`、禁用网络、有界日志） | 本机 Python 3 解释器绝对路径 |
| `RESEARCH_PDF_FONT` | 软著鉴别材料分页 PDF 与流程图单页矢量 PDF 导出 | 本机支持中文的 TrueType 字体路径（如 `simhei.ttf` / `NotoSansSC`） |
| `RESEARCH_LATEX_BIN` | LaTeX 受限 PDF 编译（强制 `-no-shell-escape`，30s 超时，保留 `lastGoodPdf`） | `xelatex` / `lualatex` / `pdflatex` 绝对路径 |
| `RESEARCH_DOCX_RENDERER` | DOCX 真分页渲染与 PDF.js 预览 | Windows 可填 `wps-com`（WPS/Word COM），跨平台可填 LibreOffice `soffice` 路径 |

### C. 远程配对计算节点与后台推送（可选）

| 环境变量 | 说明 |
| --- | --- |
| `RESEARCH_COMPUTE_NODE_URL` | 独立配对计算节点地址（远程须 HTTPS，本机回环可用 HTTP） |
| `RESEARCH_COMPUTE_NODE_TOKEN` | 计算节点 Bearer 认证令牌 |
| `RESEARCH_WEBPUSH_PUBLIC_KEY` / `..._PRIVATE_KEY` / `..._SUBJECT` | Web Push VAPID 公私钥与联系标识（私钥绝不暴露给浏览器） |

独立计算节点构建与启动示例：

```powershell
go build -o ./dist/research-compute.exe ./cmd/research-compute
$env:RESEARCH_COMPUTE_NODE_TOKEN = "your-strong-random-token"
./dist/research-compute.exe --listen 127.0.0.1:8081 --data-dir ./compute-data --name "配对计算节点"
```

---

## 备份与运维

- **一键组件体检**：点击左侧底栏「组件检查」→「检查组件」，一次核验 PDF 查看资源、Word 导出、鉴别材料 PDF、LaTeX 编译器、受限 Python 与 DOCX 真分页 6 项组件状态与版本（不泄露宿主机路径）。
- **一致性工作区备份**：点击左侧底栏「工作区备份」→「下载工作区备份」，使用 SQLite `VACUUM INTO` 生成包含完整数据库快照、内容寻址对象与 SHA-256 清单的 ZIP。
- **独立目录恢复**：支持浏览器直接上传 1 GiB 以内备份恢复至隔离副本，或通过命令行恢复大型备份：

```powershell
./dist/research-agent.exe --restore ./research-workspace.zip --data-dir ./restored-data
./dist/research-agent.exe --listen 127.0.0.1:8080 --data-dir ./restored-data
```

### 本机单文件发布包实测摘要

以下数据取自 Windows x64 无前端目录独立临时目录实测（完整记录见 [docs/acceptance.md](./docs/acceptance.md#本机包实测)）：

| 指标 | 实测值 | 目标预算 |
| --- | ---: | ---: |
| 单可执行文件体积（内嵌前端 + PDF.js） | **22.55 MiB**（ZIP 9.95 MiB） | ≤ 60 MiB |
| 首屏传输体积（HTML + JS + CSS gzip） | **234.66 KiB** | ≤ 450 KiB |
| 空库冷启动至 `/api/v1/health` 200（P95） | **218.3 ms**（历史库 104.3 ms） | ≤ 3,000 ms |
| 本地核心接口交互延迟（60 次 P95） | **13.63 ms** | ≤ 300 ms |
| 服务进程静置常驻内存（RSS） | **16.52 MiB** | ≤ 128 MiB |

---

## 测试与目录结构

```powershell
# Go 静态检查与全量回归（含卫生扫描与模板契约检查）
go vet ./...
go test ./... -count=1

# 前端类型检查与生产构建
pnpm --dir web run typecheck
pnpm --dir web run build
```

```text
research-agent/
├── cmd/
│   ├── research-agent/        # 主工作台单文件服务端入口（支持 -tags embedweb）
│   └── research-compute/      # 独立远程配对计算节点服务
├── internal/
│   ├── inference/             # OpenAI 兼容流式对话、工具调用、视觉与生图客户端
│   ├── literature/            # Crossref 检索、DOI 核验、JATS 摘要清洗与 BibTeX
│   ├── survey/                # 纯 Go 高精度市调与高级统计（WLS/EFA/Kano/PSM/CFA/SEM）
│   ├── wordexport/            # python-docx 版式预设、.docx 模板占位与专利附图导出
│   ├── wordread/              # 纯 Go DOCX/DOTX 正文、表格与分页标记安全解析
│   └── workbench/             # SQLite v68 存储、工作流、稿件、审查、脚本沙箱、备份与 HTTP API
├── web/                       # React 19 + TypeScript + Vite 8 三栏前端与 OKLCH 设计系统
├── docs/                      # 验收台账、专项操作规格与界面截图
├── PRODUCT.md                 # 产品定位与交互设计原则
└── DESIGN.md                  # OKLCH 色彩、排版、布局与组件设计系统规范
```

### 相关文档

- [验收台账与本机包实测](./docs/acceptance.md)
- [产品设计定位（PRODUCT.md）](./PRODUCT.md) · [视觉设计系统（DESIGN.md）](./DESIGN.md)
- [受限本机脚本安全规格](./docs/restricted-script.md)
- [互动问卷与市调统计说明](./docs/questionnaire.md)
- [软件著作权材料与字体配置](./docs/software-registration.md)
- [专利技术交底与附图流程](./docs/patent-disclosure.md)
- [工程项目静态预览说明](./docs/engineering-preview.md)
