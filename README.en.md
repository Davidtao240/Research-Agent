<div align="center">

# Research-Agent · Local-First Research Workbench

**A local-first, evidence-traceable, BYO-model web workbench for end-to-end academic research**

<p>
  <a href="./README.md">简体中文</a> · <strong>English</strong>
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
  <a href="#highlights">Highlights</a> ·
  <a href="#screenshots">Screenshots</a> ·
  <a href="#feature-overview">Feature Overview</a> ·
  <a href="#quick-start">Quick Start</a> ·
  <a href="#configuration">Configuration</a> ·
  <a href="#backup--operations">Backup &amp; Ops</a> ·
  <a href="./docs/acceptance.md">Acceptance Ledger</a>
</p>

</div>

---

**Research-Agent** is a **local-first web workbench** built for academic researchers, graduate students, lab engineers, and modeling/data competition teams. It compiles the entire frontend and PDF.js assets into a single ~23 MiB executable backed by local SQLite (WAL, Schema v68) and a SHA-256 content-addressed object store—supporting offline browsing, restart-resilient workflows, and verifiable ZIP backups.

> **Core Philosophy**: Bring-Your-Own-Model (BYO) only—connect any OpenAI-compatible endpoint via runtime environment variables with zero credential persistence, zero cloud lock-in, and zero billing/credit/quota accounts. Project isolation, SHA-256 integrity checks, optimistic concurrency control, and idempotent requests are enforced throughout.

---

## Screenshots

<table>
  <tr>
    <td width="50%">
      <img src="./docs/assets/workbench-home-light.png" alt="Home and 21 Research Templates Gallery (Light Mode)" />
      <p align="center"><sub><strong>Home &amp; 21-Template Categorized Gallery</strong> · Pure white canvas, cool-neutral sidebar, 3 creation modes</sub></p>
    </td>
    <td width="50%">
      <img src="./docs/assets/workbench-project-copilot.png" alt="Three-Pane Project Workspace with Docked AI Copilot" />
      <p align="center"><sub><strong>Three-Pane Domain Workspace</strong> · 8 structured domain tabs + docked right-hand AI Copilot</sub></p>
    </td>
  </tr>
  <tr>
    <td width="50%">
      <img src="./docs/assets/workbench-manuscript-dark.png" alt="Obsidian Dark Mode Manuscript Workspace" />
      <p align="center"><sub><strong>Obsidian Dark Mode</strong> · Manuscript editing, batch version restore &amp; edit history</sub></p>
    </td>
    <td width="50%">
      <img src="./docs/assets/workbench-system-components.png" alt="System Settings and 6 Local External Component Probes" />
      <p align="center"><sub><strong>System &amp; Environment</strong> · 6-component readiness check (PDF.js / Word / XeLaTeX / WPS / Python)</sub></p>
    </td>
  </tr>
</table>

---

## Highlights

- **Modern Three-Pane Desktop-Grade UI**: Inspired by Linear, Notion, and Cursor—featuring a collapsible left project/system navigation rail, a streamlined breadcrumb topbar with notification popover, **8 structured project domain tabs** (Overview, Workflow, Manuscripts, Materials, Lab & Survey, Diagrams & Output, Conversation, Settings), and a toggleable **right-hand docked AI Copilot split pane**. Ships with full **Light / Obsidian Dark / System** theming and instant **Chinese (`zh-CN`) / English (`en`)** switching.
- **21 Research Templates & 17 Ordered Workflows**: Covers Freeform Research, Full Research Pipeline, Topic Selection, Thesis Proposal, Literature Review, Paper Writing, Chinese Academic Paper, Humanities Paper, Degree Thesis, Draft from Existing Materials, Course Paper, Course Report, Experiment Plan, Market Research, Interactive Survey, Math Modeling Contests (with **22 built-in 2026 contest specs**), Big Data Contests, Software Copyright Filing, Patent Disclosure, Multi-Round Review, and Engineering Projects.
- **End-to-End SHA-256 Evidence Traceability**: Every uploaded material, manuscript revision, Crossref DOI citation, PDF page quote, Word excerpt, statistical report, and workflow artifact is pinned by `versionId` and SHA-256 digest. When upstream CSVs or PDFs change, the Research Memory panel and Staged Manuscript Check automatically flag affected claims and mismatched numbers.
- **Pure-Go High-Precision Statistics Suite**: Zero-dependency local statistical analysis covering descriptive stats, weighted means & cross-tabs, Cronbach's α (weighted & unweighted), OLS & WLS regression, KMO/Bartlett & Varimax EFA, Kano, PSM price sensitivity, Conjoint analysis, CFA, SEM path modeling with covariance fit indices (χ²/df, CFI, TLI, RMSEA, SRMR), and Cochran sample-size planning (verified against NumPy/SciPy to `1e-4`).
- **Publication-Grade Word & LaTeX Pipelines**: Markdown + KaTeX preview, 4 academic Word layout presets + custom institutional `.docx` template placeholder filling, real DOCX true pagination via WPS COM or LibreOffice rendered in PDF.js, and 4 deterministic LaTeX presets with restricted `xelatex` compilation (`-no-shell-escape`, exact Markdown line diagnostics, and preserved `lastGoodPdf` fallback on compile failure).
- **Single-Binary Efficiency & Reliability**: Embedded single binary weighs **22.55 MiB**, cold start P95 **218 ms**, idle RSS **16.5 MiB**; includes atomic SQLite `VACUUM INTO` backups, single-project archive ZIP export/import, and disconnect-resilient remote paired compute jobs.

---

## Feature Overview

| Domain | Capabilities |
| --- | --- |
| **Projects & Memory** | Template / conversational draft / ZIP archive project creation; separate display name & research title; archive/restore & safe cascade delete preview; Research Memory summary (brief, structured experiment/script logs, cross-stage evidence chain, stale claim alerts); real-time project event stream (JSON + SSE `Last-Event-ID`). |
| **AI Collaboration** | 5 collaboration modes (Q&A Only through Auto-Advance); attach up to 4 material/Word/PDF quotes and 4 manuscript selections per turn; function-calling task cards for plans, localized edits, checks, and workflow ranges; per-project technical caps (`max_model_runs`, `max_output_tokens`). |
| **Automated Workflows** | 17 ordered multi-step workflows with launch modes, custom step reordering (hard-dependency validation), optional step skipping, restart-safe checkpoints, per-step retry budgets (1–5), range resume, single-step rerun (marks downstream stale while preserving historical downloads), manual Markdown acceptance, and `evidenceTaskIds` linking. |
| **Manuscripts & Reviews** | UTF-8 Markdown/CSV/HTML editor (4 zoom steps, full-project path search, `409` conflict draft protection, line-by-line version diff, batch version restore with pre-restore snapshots, persistent per-edit undo); 3 independent review modes: **Staged Deterministic Check** (with paired-metric numeric cross-check), **Simulated Peer Review** (targeted revision + auto-recheck), and **Multi-Round Auto-Review**. |
| **Materials & Literature** | Multi-version 64 MiB uploads; PDF.js pagination/rotation/text quotes; Word excerpts & true-paginated DOCX preview; CSV/TSV automatic PII masking (phone/ID/email/card) in previews and model context; safe ZIP/TAR.GZ listing & code/LaTeX line-numbered preview; Crossref search, DOI verification, JATS abstract cleaning, Open Access links, and BibTeX export. |
| **Compute & Surveys** | High-precision decimal paired metric comparisons (scatter/bar/line SVGs, raw row-number evidence); remote compute node (`research-compute`) with async jobs, disconnect recovery, selective artifact fetch, and cancel recovery; isolated local Python runner (`-I -B`, network disabled, bounded logs, SHA-256 publish); interactive questionnaire branching; `.csv`/`.xlsx`/`.xls`/`.sav` survey import & statistics. |
| **Diagrams, Multimodal & Tools** | Interactive flowchart canvas (SVG / 1920×1280 PNG / vector PDF); sandboxed editable HTML diagrams; BYO vision review & async AI image generation/redraw; software copyright bundles & paginated source/manual PDFs; patent disclosure Word export with embedded figures; multi-file isolated static app preview; unified ZIP bundler (up to 24 items / 32 MiB). |
| **Ops & Notifications** | Persistent in-app notification center (pagination, mark-read, deep links to task/workflow/review), tab desktop notifications, optional Service Worker + Web Push subscriptions; 6-component health check; storage telemetry, cache eviction, and atomic ZIP backup/restore. |

---

## Architecture

```mermaid
flowchart LR
    Browser["Three-Pane Web UI (React 19 + Vite 8 + PDF.js)"] -->|HTTP / SSE / Range| Server["Single-Binary Go Server (cmd/research-agent)"]
    Server --> DB["SQLite WAL (Schema v68) + SHA-256 Object Store"]
    Server -->|Optional Local Env| LocalTools["Optional Local Components\npython-docx · xlrd/pyreadstat · Python(-I -B)\nXeLaTeX(-no-shell-escape) · WPS/LibreOffice · TTF"]
    Server -->|HTTPS + Bearer| Compute["Remote Compute Node\n(cmd/research-compute)"]
    Server -->|HTTPS + Bearer| Models["User BYO OpenAI-Compatible API\nChat · Workflow · Review · Edit · Vision · Image"]
    Server -->|HTTPS| Crossref["Crossref Public Metadata API"]
```

---

## Quick Start

### Prerequisites

- **Go** `1.27+`
- **Node.js** `22.13+` or `24+`
- **pnpm** `10.30.3+`

### 1. Build Single Embedded Production Binary (Recommended)

```bash
# 1. Install frontend dependencies and build production assets
pnpm --dir web install --frozen-lockfile
pnpm --dir web run typecheck
pnpm --dir web run build

# 2. Build standalone executable with embedded Web UI & PDF.js assets
go build -tags embedweb -trimpath -ldflags "-s -w" -o ./dist/research-agent ./cmd/research-agent

# 3. Launch workbench (loopback-only by default, data stored in ./data)
./dist/research-agent --listen 127.0.0.1:8080 --data-dir ./data
```

Open **<http://127.0.0.1:8080>** in your browser. On Windows, output `./dist/research-agent.exe`. The embedded binary can be copied to any standalone folder and run without `web/dist`.

### 2. Development Mode

```bash
# Terminal 1: Go backend (reads web/dist without -tags embedweb)
go run ./cmd/research-agent --listen 127.0.0.1:8080 --data-dir ./data

# Terminal 2: Vite frontend dev server
pnpm --dir web run dev
```

---

## Configuration

All credentials and host paths are injected exclusively via process environment variables—never written into the database, backups, source files, or logs.

### A. User-Supplied Models (OpenAI-Compatible)

| Environment Variable | Description | Example |
| --- | --- | --- |
| `RESEARCH_MODEL_BASE_URL` | API base URL (HTTPS or loopback HTTP) | `https://api.example.com/v1` |
| `RESEARCH_MODEL_API_KEY` | API bearer token (in-memory only) | `YOUR_API_KEY` |
| `RESEARCH_MODEL_NAME` | Default global model (streaming Chat Completions) | `gpt-6.2-sol` |
| `RESEARCH_MODEL_REASONING_EFFORT` | Optional reasoning effort (`low`/`medium`/`high`/`max`) | `max` |
| `RESEARCH_CONVERSATION_MODEL_NAME` / `..._REASONING_EFFORT` | Alternate conversation model & effort | — |
| `RESEARCH_WORKFLOW_MODEL_NAME` / `..._REASONING_EFFORT` | Alternate workflow model & effort | — |
| `RESEARCH_WORKFLOW_MODEL_TEMPLATES` | Comma-separated template IDs defaulting to workflow model | `experiment,paper` |
| `RESEARCH_REVIEW_MODEL_NAME` / `..._REASONING_EFFORT` | Dedicated peer-review & auto-review model | — |
| `RESEARCH_EDIT_MODEL_NAME` / `..._REASONING_EFFORT` | Dedicated selection & targeted revision model | — |
| `RESEARCH_VISION_MODEL_NAME` / `..._REASONING_EFFORT` | Dedicated vision model for image review | `gpt-6.2-sol` |
| `RESEARCH_IMAGE_MODEL_NAME` / `RESEARCH_IMAGE_MODEL_QUALITY` | Image generation model & quality (`auto`) | `gpt-image-2.6-sunburst` |

### B. Optional Local External Components

| Environment Variable | Capability Unlocked | Requirements |
| --- | --- | --- |
| `RESEARCH_WORD_PYTHON` | Word layout presets, `.docx` template filling & patent figure Word export | Python venv with [requirements.txt](./internal/wordexport/requirements.txt) (`python-docx`, `Pillow`) |
| `RESEARCH_SURVEY_PYTHON` | Isolated `.xls` & `.sav` survey conversion (falls back to `RESEARCH_SCRIPT_PYTHON`) | Python venv with `xlrd` / `pyreadstat` |
| `RESEARCH_SCRIPT_PYTHON` | Restricted local Python sandbox (`-I -B`, no network, bounded logs) | Absolute path to Python 3 executable |
| `RESEARCH_PDF_FONT` | Software copyright paginated PDF & flowchart vector PDF export | Local CJK TrueType font path (e.g. `simhei.ttf` / `NotoSansSC`) |
| `RESEARCH_LATEX_BIN` | Restricted LaTeX PDF compilation (`-no-shell-escape`, 30s timeout, `lastGoodPdf`) | Absolute path to `xelatex` / `lualatex` / `pdflatex` |
| `RESEARCH_DOCX_RENDERER` | True-paginated DOCX rendering in PDF.js | `wps-com` (Windows WPS/Word COM) or path to LibreOffice `soffice` |

### C. Remote Compute Node & Web Push (Optional)

| Environment Variable | Description |
| --- | --- |
| `RESEARCH_COMPUTE_NODE_URL` | Remote paired compute node URL (HTTPS remotely, HTTP on loopback) |
| `RESEARCH_COMPUTE_NODE_TOKEN` | Bearer token for `cmd/research-compute` |
| `RESEARCH_WEBPUSH_PUBLIC_KEY` / `..._PRIVATE_KEY` / `..._SUBJECT` | Web Push VAPID keys & subject (private key is never exposed to browsers) |

```bash
go build -o ./dist/research-compute ./cmd/research-compute
RESEARCH_COMPUTE_NODE_TOKEN="your-strong-random-token" \
  ./dist/research-compute --listen 127.0.0.1:8081 --data-dir ./compute-data --name "Paired Compute Node"
```

---

## Backup & Operations

- **6-Component Health Check**: Open **System → Components** in the bottom-left sidebar and run a check to verify PDF.js assets, Word export, Software PDF font, LaTeX compiler, Restricted Python, and DOCX true pagination without exposing host paths.
- **Consistent Workspace Backup**: Open **System → Workspace Backup** to download an atomic SQLite `VACUUM INTO` snapshot + SHA-256 object store ZIP.
- **CLI Restore to New Directory**:

```bash
./dist/research-agent --restore ./research-workspace.zip --data-dir ./restored-data
./dist/research-agent --listen 127.0.0.1:8080 --data-dir ./restored-data
```

### Measured Single-Binary Performance (Windows x64)

Full benchmark details are recorded in [docs/acceptance.md](./docs/acceptance.md#本机包实测):

| Metric | Measured | Target Budget |
| --- | ---: | ---: |
| Embedded Single Binary Size | **22.55 MiB** (ZIP 9.95 MiB) | ≤ 60 MiB |
| First-Load Payload (HTML + JS + CSS gzip) | **234.66 KiB** | ≤ 450 KiB |
| Cold Start to `/api/v1/health` 200 (P95) | **218.3 ms** (existing DB: 104.3 ms) | ≤ 3,000 ms |
| Local Core API Latency (60 requests P95) | **13.63 ms** | ≤ 300 ms |
| Idle Process Resident Memory (RSS) | **16.52 MiB** | ≤ 128 MiB |

---

## Testing & Project Structure

```bash
go vet ./...
go test ./... -count=1
pnpm --dir web run typecheck
pnpm --dir web run build
```

```text
research-agent/
├── cmd/
│   ├── research-agent/        # Standalone workbench server (-tags embedweb)
│   └── research-compute/      # Standalone remote paired compute node
├── internal/
│   ├── inference/             # OpenAI-compatible streaming, tools, vision & image client
│   ├── literature/            # Crossref search, DOI verification, JATS cleaning & BibTeX
│   ├── survey/                # Pure-Go survey & advanced stats (WLS/EFA/Kano/PSM/CFA/SEM)
│   ├── wordexport/            # python-docx presets, .docx templates & patent figures
│   ├── wordread/              # Pure-Go DOCX/DOTX text, table & page-break reader
│   └── workbench/             # SQLite v68 store, workflows, manuscripts, reviews, sandbox & API
├── web/                       # React 19 + TypeScript + Vite 8 three-pane UI & OKLCH tokens
├── docs/                      # Acceptance ledger, feature specs & UI screenshots
├── PRODUCT.md                 # Product strategy & design principles
└── DESIGN.md                  # OKLCH color, typography, layout & component specifications
```

### Documentation

- [Acceptance Ledger & Benchmarks](./docs/acceptance.md)
- [Product Strategy (PRODUCT.md)](./PRODUCT.md) · [Design System (DESIGN.md)](./DESIGN.md)
- [Restricted Local Script Spec](./docs/restricted-script.md)
- [Interactive Questionnaire & Survey Guide](./docs/questionnaire.md)
- [Software Copyright Filing & Font Setup](./docs/software-registration.md)
- [Patent Disclosure & Embedded Figures](./docs/patent-disclosure.md)
- [Engineering Static Preview Guide](./docs/engineering-preview.md)
