# Design System

## Visual Theme & Mood

**Scene**: A researcher at a bright desk under daylight LED lighting spending 3-hour focus blocks reading PDFs, running statistical models, and polishing Word/LaTeX manuscripts — requiring clinical readability, crisp hairline structure, and warm amber-copper focal precision without visual fatigue.

- **Color Strategy**: Restrained (pure neutral surfaces + ≤10% amber-copper primary + slate-cobalt secondary accent).
- **Brand Seed**: `oklch(0.505 0.142 46)` (deep amber-copper, derived from seed-168, WCAG AA white text ≥ 5.1:1).
- **Default Theme**: Pure Light mode, with a full first-class Obsidian Dark mode (`data-workbench-theme="dark"`).

## Color Palette (OKLCH)

### Light Theme (`:root`)
| Token | Value | Role |
|---|---|---|
| `--bg` | `oklch(1.000 0.000 0)` | Pure white primary workspace canvas |
| `--bg-subtle` | `oklch(0.972 0.003 250)` | Sidebar rail, toolbar chrome, tab tracks |
| `--surface` | `oklch(1.000 0.000 0)` | Cards, editors, inputs, popovers |
| `--surface-elevated` | `oklch(0.986 0.002 250)` | Nested callouts, code blocks, table headers |
| `--ink` | `oklch(0.185 0.012 255)` | Primary text (>15:1 on `--bg`) |
| `--ink-secondary` | `oklch(0.390 0.012 255)` | Secondary prose & labels (>7.5:1) |
| `--muted` | `oklch(0.505 0.010 255)` | Muted metadata & placeholders (>4.8:1) |
| `--primary` | `oklch(0.505 0.142 46)` | Primary CTA, active nav indicator, focus ring |
| `--primary-hover` | `oklch(0.445 0.145 46)` | Primary hover/active fill |
| `--primary-soft` | `oklch(0.958 0.024 52)` | Selected row, active pill tint |
| `--primary-border` | `oklch(0.790 0.085 48)` | Active tab/card highlight border |
| `--accent` | `oklch(0.485 0.135 252)` | Informational links, active badges, secondary highlight |
| `--accent-soft` | `oklch(0.954 0.022 252)` | Info badge & subtle tint |
| `--success` / `--success-soft` | `oklch(0.460 0.125 152)` / `oklch(0.952 0.028 152)` | Ready, passed, verified states |
| `--warning` / `--warning-soft` | `oklch(0.535 0.140 72)` / `oklch(0.962 0.036 78)` | Stale, pending review, caution states |
| `--error` / `--error-soft` | `oklch(0.505 0.185 26)` / `oklch(0.958 0.030 24)` | Validation errors, conflicts, failed runs |
| `--line` | `oklch(0.908 0.004 250)` | Hairline structural borders |
| `--control-line` | `oklch(0.815 0.008 250)` | Interactive control borders |

### Dark Theme (`:root[data-workbench-theme='dark']`)
| Token | Value | Role |
|---|---|---|
| `--bg` | `oklch(0.138 0.004 255)` | Obsidian canvas |
| `--bg-subtle` | `oklch(0.168 0.005 255)` | Sidebar & topbar chrome |
| `--surface` | `oklch(0.188 0.006 255)` | Panel & card surfaces |
| `--surface-elevated` | `oklch(0.222 0.007 255)` | Table headers, code surfaces, hover fills |
| `--ink` | `oklch(0.945 0.004 255)` | Primary text (>14:1) |
| `--ink-secondary` | `oklch(0.805 0.006 255)` | Secondary text |
| `--muted` | `oklch(0.675 0.008 255)` | Metadata (>5.2:1) |
| `--primary` | `oklch(0.575 0.150 46)` | Saturated primary button fill (white text) |
| `--primary-text` | `oklch(0.755 0.135 50)` | Readable amber-copper link/icon text on dark bg |
| `--primary-hover` | `oklch(0.625 0.155 46)` | Primary hover fill |
| `--primary-soft` | `oklch(0.245 0.036 48)` | Selected row / pill fill |
| `--accent` / `--accent-soft` | `oklch(0.705 0.135 252)` / `oklch(0.245 0.036 252)` | Links & info pills |
| `--line` / `--control-line` | `oklch(0.272 0.006 255)` / `oklch(0.365 0.008 255)` | Crisp dark hairlines |

## Typography

- **UI Sans**: `'IBM Plex Sans', 'PingFang SC', 'Hiragino Sans GB', 'Microsoft YaHei', 'Noto Sans CJK SC', system-ui, -apple-system, sans-serif`
- **Monospace**: `'IBM Plex Mono', 'Cascadia Code', ui-monospace, SFMono-Regular, Menlo, Consolas, monospace`
- **Scale** (fixed `rem` product scale): `0.75rem` (caption/badge) · `0.8125rem` (dense UI/table) · `0.875rem` (body/controls) · `0.9375rem` (panel heading) · `1.125rem` (section title) · `1.375rem` (page title)
- **Numbers**: `font-variant-numeric: tabular-nums` on all stats, counts, versions, dates, and line numbers.

## Radii, Elevation & Z-Index

- **Radii**: `--radius-sm: 0.3125rem` (5px), `--radius: 0.4375rem` (7px controls), `--radius-md: 0.625rem` (10px panels/cards), `--radius-pill: 999px` (pills/badges). Never ≥32px on cards.
- **Elevation**: Flat hairline borders (`1px solid var(--line)`) on structural surfaces. Subtle defined shadow (`0 4px 12px oklch(0 0 0 / 0.08)`) ONLY on floating popovers and drawers — never paired with heavy shadows on static cards.
- **Z-index scale**: `--z-sticky: 20`, `--z-dropdown: 40`, `--z-drawer: 60`, `--z-modal: 80`, `--z-toast: 100`.

## Layout Architecture

1. **Three-Pane App Shell (`100dvh` viewport)**
   - **Left Sidebar (`272px`, collapsible)**: Brand mark, primary "+ 新建项目" CTA, Active/Archived segmented scope switcher, instant search bar, compact project list with template tags & active selection state, and pinned bottom System Utilities rail (`模型连接` / `计算节点` / `工作区备份` / `本机组件`).
   - **Top Bar (`52px` sticky)**: Sidebar toggle, dynamic breadcrumb (`工作台 / 项目名`), quick theme switch, `中/EN` language toggle, AI Copilot split-pane toggle (when inside a project), and Notification popover button with live unread dot.
   - **Center Main Stage (fluid, `max-width: 1200px` centered inside scroll container)**:
     - **Home / Create Mode**: Visual 21-template categorized gallery + streamlined creation card + tab switch for "对话草稿建项" & "导入项目归档 ZIP".
     - **System Utility View / Drawer**: Clicking any bottom sidebar utility opens a focused, uncluttered system settings panel with instant return to current project.
     - **Project Workspace Mode**: Compact project header strip (title, status badge, template tag, revision, quick meta) + horizontal domain tab bar (`总览与记忆` · `自动工作流` · `稿件与排版` · `资料与文献` · `实验与市调` · `图表与成果` · `对话协同` · `项目设置`).
   - **Right AI Copilot Split Pane (`400px–440px`, optional dock on ≥1200px)**: Keeps `Conversation` live alongside manuscripts, materials, or workflows; gracefully collapses into the `对话协同` tab on smaller viewports without losing conversation state.

## Motion

- Purposeful `150ms–200ms cubic-bezier(0.16, 1, 0.3, 1)` transitions on interactive backgrounds, border highlights, sidebar width, and drawer slides.
- Full `@media (prefers-reduced-motion: reduce)` instant fallback.
