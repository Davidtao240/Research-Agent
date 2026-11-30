import { lazy, Suspense, useEffect, useEffectEvent, useRef, useState } from 'react'
import type { MouseEvent } from 'react'
import { ComputeNode } from './ComputeNode'
import { CreateProjectForm } from './CreateProjectForm'
import type { CreateProjectLaunchOptions } from './CreateProjectForm'
import {
  ArchiveIcon, BrandMarkIcon, CheckShieldIcon, ChevronRightIcon, CopilotPaneIcon,
  CpuIcon, PlusIcon, ServerIcon, SidebarToggleIcon,
} from './Icons'
import { ModelConnection } from './ModelConnection'
import { readReviewLink } from './notificationApi'
import type { ReviewLink } from './notificationApi'
import { Notifications } from './Notifications'
import { ProjectArchiveImport } from './ProjectArchiveImport'
import { ProjectDetails } from './ProjectDetails'
import type { ProjectDomainTab } from './ProjectDetails'
import { ProjectDraftPanel } from './ProjectDraftPanel'
import { ProjectList, useProjectList } from './ProjectList'
import { listProjectTemplates } from './projectTemplates'
import type { ProjectTemplate } from './projectTemplates'
import { errorMessage } from './projects'
import type { Project } from './projects'
import type { TaskLink } from './tasks'
import type { WorkflowRunLink } from './WorkflowRunHistory'
import { WorkspaceBackup } from './WorkspaceBackup'
import { WorkspaceComponents } from './WorkspaceComponents'
import { WorkbenchAssistant } from './WorkbenchAssistant'
import type { AssistantQuickTarget } from './WorkbenchAssistant'
import { useWorkbenchPreferences, WorkbenchPreferences } from './WorkbenchPreferences'
import { LocaleProvider, t } from './i18n'

type Catalog = { kind: 'loading' } | { kind: 'ready'; items: ProjectTemplate[] } | { kind: 'error'; message: string }
type SystemSection = 'model' | 'compute' | 'backup' | 'components'
type CreateModeTab = 'form' | 'draft' | 'import'

export type ProjectTarget =
  | (TaskLink & { workflowRunId?: never; reviewId?: never })
  | (WorkflowRunLink & { taskId?: never; reviewId?: never })
  | (ReviewLink & { taskId?: never; workflowRunId?: never })

type Selection = { projectId: string | null; target?: ProjectTarget }

function selectedFromUrl(): Selection {
  const params = new URLSearchParams(window.location.search)
  const projectId = params.get('project')
  const workflowRunId = params.get('workflowRun')
  const taskId = params.get('task')
  if (projectId && workflowRunId) return { projectId, target: { workflowRunId } }
  if (projectId && taskId) return { projectId, target: { taskId } }
  const target = readReviewLink(params.get('review'), params.get('reviewVersion'), params.get('reviewKind'))
  if (projectId && target) return { projectId, target }
  return { projectId }
}

function sameSelection(a: Selection, b: Selection) {
  const aReview = a.target?.reviewId ? a.target : undefined
  const bReview = b.target?.reviewId ? b.target : undefined
  return a.projectId === b.projectId && a.target?.taskId === b.target?.taskId
    && a.target?.workflowRunId === b.target?.workflowRunId
    && aReview?.reviewId === bReview?.reviewId && aReview?.reviewVersionId === bReview?.reviewVersionId
    && aReview?.reviewKind === bReview?.reviewKind
}

function projectUrl(projectId: string | null, target?: ProjectTarget) {
  const url = new URL(window.location.href)
  const previousProject = url.searchParams.get('project')
  if (projectId === null) url.searchParams.delete('project')
  else url.searchParams.set('project', projectId)
  if (projectId === null || projectId !== previousProject || target) {
    url.searchParams.delete('tab')
    url.searchParams.delete('scriptRun')
  }
  if (projectId !== null && target?.taskId) url.searchParams.set('task', target.taskId)
  else url.searchParams.delete('task')
  if (projectId !== null && target?.workflowRunId) url.searchParams.set('workflowRun', target.workflowRunId)
  else url.searchParams.delete('workflowRun')
  if (projectId !== null && target?.reviewId) {
    url.searchParams.set('review', target.reviewId)
    url.searchParams.set('reviewVersion', target.reviewVersionId)
    url.searchParams.set('reviewKind', target.reviewKind)
  } else {
    url.searchParams.delete('review')
    url.searchParams.delete('reviewVersion')
    url.searchParams.delete('reviewKind')
  }
  url.hash = ''
  return url.href
}

const copilotKey = 'research-agent.appearance.copilot'
function readCopilotDefault(): boolean {
  try {
    const saved = localStorage.getItem(copilotKey)
    if (saved === 'open') return true
    if (saved === 'closed') return false
  } catch {
    // Fallback to responsive default.
  }
  return typeof window !== 'undefined' && window.innerWidth >= 1360
}

const QuestionnaireRespond = lazy(() => import('./QuestionnaireRespond'))

export function App() {
  const publicId = new URLSearchParams(window.location.search).get('questionnaire')
  if (publicId === null) return <Workbench />

  return (
    <Suspense fallback={<main className="workbench"><p role="status">正在读取问卷…</p></main>}>
      <QuestionnaireRespond key={publicId} publicId={publicId} />
    </Suspense>
  )
}

function Workbench() {
  const [selection, setSelection] = useState(selectedFromUrl)
  const { projectId: selectedId, target } = selection
  const [projectLaunch, setProjectLaunch] = useState<(CreateProjectLaunchOptions & { projectId: string }) | undefined>()
  const [catalog, setCatalog] = useState<Catalog>({ kind: 'loading' })
  const [systemSection, setSystemSection] = useState<SystemSection | null>(null)
  const [createTab, setCreateTab] = useState<CreateModeTab>('form')
  const [copilotOpen, setCopilotOpen] = useState<boolean>(readCopilotDefault)
  const [requestedTab, setRequestedTab] = useState<{ tab: ProjectDomainTab; seq: number } | undefined>()
  const list = useProjectList()
  const preferences = useWorkbenchPreferences()
  const heading = useRef<HTMLHeadingElement>(null)
  const focusOnNavigate = useRef(false)
  const creating = selectedId === null
  const catalogLoading = catalog.kind === 'loading'
  const templateItems = catalog.kind === 'ready' ? catalog.items : []

  useEffect(() => {
    if (!creating || !catalogLoading) return
    const controller = new AbortController()
    const signal = AbortSignal.any([controller.signal, AbortSignal.timeout(10_000)])
    void listProjectTemplates(signal).then(({ items }) => {
      if (!controller.signal.aborted) setCatalog({ kind: 'ready', items })
    }).catch((cause: unknown) => {
      if (!controller.signal.aborted) setCatalog({ kind: 'error', message: errorMessage(cause) })
    })
    return () => controller.abort()
  }, [creating, catalogLoading])

  const syncSelection = useEffectEvent(() => {
    const next = selectedFromUrl()
    if (sameSelection(next, selection)) return
    setSystemSection(null)
    focusOnNavigate.current = true
    setSelection(next)
  })

  useEffect(() => {
    const onPopState = () => syncSelection()
    window.addEventListener('popstate', onPopState)
    return () => window.removeEventListener('popstate', onPopState)
  }, [])

  useEffect(() => {
    if (focusOnNavigate.current) {
      heading.current?.focus()
      focusOnNavigate.current = false
    }
  }, [selection, systemSection])

  function navigate(projectId: string | null, nextTarget?: ProjectTarget) {
    setSystemSection(null)
    const next = { projectId, target: nextTarget }
    if (!sameSelection(next, selectedFromUrl())) window.history.pushState(null, '', projectUrl(projectId, nextTarget))
    else if (!nextTarget) {
      heading.current?.focus()
      return
    }
    focusOnNavigate.current = true
    setSelection(next)
  }

  function followProjectLink(event: MouseEvent<HTMLAnchorElement>, projectId: string | null, nextTarget?: ProjectTarget) {
    if (event.defaultPrevented || event.button !== 0 || event.metaKey || event.ctrlKey || event.shiftKey || event.altKey) return
    event.preventDefault()
    navigate(projectId, nextTarget)
  }

  function handleCreated(project: Project, options?: CreateProjectLaunchOptions) {
    list.refresh()
    setProjectLaunch(options ? { projectId: project.projectId, ...options } : undefined)
    if (options?.startMode === 'collaborate') setCopilotOpen(true)
    if (selectedFromUrl().projectId === null) navigate(project.projectId)
  }

  function toggleCopilot() {
    setCopilotOpen((current) => {
      const next = !current
      try { localStorage.setItem(copilotKey, next ? 'open' : 'closed') } catch { /* ignore */ }
      return next
    })
  }

  function openSystem(section: SystemSection) {
    setSystemSection((current) => (current === section ? null : section))
    window.setTimeout(() => {
      const selector = section === 'model' ? '.model-connection'
        : section === 'compute' ? '.compute-node'
          : section === 'backup' ? '.workspace-backup' : '.workspace-components'
      const el = document.querySelector<HTMLDetailsElement>(selector)
      if (el) {
        el.open = true
        el.scrollIntoView({ behavior: 'smooth', block: 'start' })
      }
    }, 40)
  }

  function handleQuickNavigate(quick: AssistantQuickTarget) {
    if (quick === 'components') {
      openSystem('components')
      return
    }
    setSystemSection(null)
    setRequestedTab((prev) => ({ tab: quick, seq: (prev?.seq ?? 0) + 1 }))
  }

  const locale = preferences.language
  const currentProject = selectedId ? list.items.find((p) => p.projectId === selectedId) : undefined
  const activeHeading = systemSection !== null
    ? t(locale, 'shell.systemTitle')
    : selectedId === null
      ? t(locale, 'app.newProject')
      : (currentProject?.displayName || currentProject?.title || t(locale, 'app.projectDetails'))

  return (
    <LocaleProvider value={locale}>
      <div className="app-shell" data-sidebar-hidden={preferences.sidebarHidden}>
        {/* Left Collapsible Navigation & Project Sidebar */}
        <aside className="app-sidebar" hidden={preferences.sidebarHidden} aria-label={t(locale, 'projects.title')}>
          <div className="sidebar-brand">
            <a className="brand-link" href={projectUrl(null)} onClick={(e) => followProjectLink(e, null)}>
              <span className="brand-mark"><BrandMarkIcon size={15} /></span>
              <span>{t(locale, 'app.title')}</span>
            </a>
            <button
              className="icon-btn"
              type="button"
              aria-label={t(locale, 'prefs.hideProjects')}
              title={t(locale, 'prefs.hideProjects')}
              onClick={preferences.toggleSidebar}
            >
              <SidebarToggleIcon size={16} />
            </button>
          </div>

          <div className="sidebar-create-wrap">
            <a
              className="button primary sidebar-create-btn"
              href={projectUrl(null)}
              onClick={(event) => {
                setCreateTab('form')
                followProjectLink(event, null)
              }}
            >
              <PlusIcon size={15} />
              <span>{t(locale, 'app.newProject')}</span>
            </a>
          </div>

          <div className="sidebar-projects-scroll">
            <ProjectList
              list={list}
              hidden={preferences.sidebarHidden}
              selectedId={systemSection === null ? selectedId : null}
              hrefFor={projectUrl}
              onOpen={followProjectLink}
            />
          </div>

          <nav className="sidebar-footer" aria-label={t(locale, 'shell.system')}>
            <span className="sidebar-section-label">{t(locale, 'shell.system')}</span>
            <button type="button" className="sidebar-nav-btn" data-active={systemSection === 'model'}
              onClick={() => openSystem('model')}>
              <CpuIcon size={15} />
              <span>{t(locale, 'section.modelConnection')}</span>
            </button>
            <button type="button" className="sidebar-nav-btn" data-active={systemSection === 'compute'}
              onClick={() => openSystem('compute')}>
              <ServerIcon size={15} />
              <span>{t(locale, 'section.computeNode')}</span>
            </button>
            <button type="button" className="sidebar-nav-btn" data-active={systemSection === 'backup'}
              onClick={() => openSystem('backup')}>
              <ArchiveIcon size={15} />
              <span>{t(locale, 'section.workspaceBackup')}</span>
            </button>
            <button type="button" className="sidebar-nav-btn" data-active={systemSection === 'components'}
              onClick={() => openSystem('components')}>
              <CheckShieldIcon size={15} />
              <span>{t(locale, 'section.workspaceComponents')}</span>
            </button>
          </nav>
        </aside>

        {/* Main Right Column: Topbar + Stage */}
        <div className="app-main-col">
          <header className="app-topbar">
            <div className="topbar-left">
              <button
                className="icon-btn"
                type="button"
                aria-expanded={!preferences.sidebarHidden}
                aria-controls="project-index"
                aria-label={t(locale, preferences.sidebarHidden ? 'prefs.showProjects' : 'prefs.hideProjects')}
                title={t(locale, preferences.sidebarHidden ? 'prefs.showProjects' : 'prefs.hideProjects')}
                onClick={preferences.toggleSidebar}
              >
                <SidebarToggleIcon size={16} />
              </button>
              <nav className="topbar-breadcrumb" aria-label="Breadcrumb">
                <a className="topbar-crumb-root" href={projectUrl(null)} onClick={(e) => followProjectLink(e, null)}>
                  {t(locale, 'app.title')}
                </a>
                <ChevronRightIcon size={14} className="topbar-crumb-sep" />
                <h1 id="workspace-title" ref={heading} tabIndex={-1} className="topbar-title" dir="auto">
                  {activeHeading}
                </h1>
              </nav>
            </div>

            <div className="topbar-right">
              {selectedId !== null && systemSection === null && (
                <button
                  className="ghost-btn"
                  type="button"
                  aria-pressed={copilotOpen}
                  onClick={toggleCopilot}
                  title={t(locale, copilotOpen ? 'shell.copilotClose' : 'shell.copilotOpen')}
                >
                  <CopilotPaneIcon size={15} />
                  <span>{t(locale, 'shell.copilotTitle')}</span>
                </button>
              )}
              <WorkbenchPreferences
                theme={preferences.theme}
                chooseTheme={preferences.chooseTheme}
                language={preferences.language}
                chooseLanguage={preferences.chooseLanguage}
              />
              <Notifications hrefFor={projectUrl} onOpen={followProjectLink} onNavigate={navigate} language={locale} />
            </div>
          </header>

          <main className="app-stage">
            {/* System Settings View (keeps all 4 system panels mounted or cleanly revealed) */}
            <section className="system-canvas" hidden={systemSection === null} aria-label={t(locale, 'shell.systemTitle')}>
              <header className="system-header">
                <div className="system-header-copy">
                  <h2>{t(locale, 'shell.systemTitle')}</h2>
                  <p className="home-subtitle">{t(locale, 'shell.systemSubtitle')}</p>
                </div>
                <button type="button" className="button outline" onClick={() => setSystemSection(null)}>
                  {t(locale, 'shell.backToWorkspace')}
                </button>
              </header>
              <div className="system-sections">
                <ModelConnection />
                <ComputeNode />
                <WorkspaceBackup />
                <WorkspaceComponents />
              </div>
            </section>

            {/* Home / New Project Creation View */}
            <section className="home-canvas" hidden={!creating || systemSection !== null} aria-labelledby="home-create-heading">
              <header className="home-header">
                <h2 id="home-create-heading">{t(locale, 'app.newProject')}</h2>
                <p className="home-subtitle">{t(locale, 'shell.createSubtitle')}</p>
              </header>

              <div className="segmented-tabs" role="tablist" aria-label={t(locale, 'app.newProject')}>
                <button type="button" role="tab" className="segmented-tab"
                  aria-selected={createTab === 'form'} onClick={() => setCreateTab('form')}>
                  {t(locale, 'shell.createTabForm')}
                </button>
                <button type="button" role="tab" className="segmented-tab"
                  aria-selected={createTab === 'draft'} onClick={() => setCreateTab('draft')}>
                  {t(locale, 'shell.createTabDraft')}
                </button>
                <button type="button" role="tab" className="segmented-tab"
                  aria-selected={createTab === 'import'} onClick={() => setCreateTab('import')}>
                  {t(locale, 'shell.createTabImport')}
                </button>
              </div>

              {catalog.kind === 'loading' && (
                <p className="workspace-note" role="status">{t(locale, 'app.loadingCatalog')}</p>
              )}
              {catalog.kind === 'error' && (
                <div className="request-error">
                  <p role="alert">{t(locale, 'app.catalogErrorPrefix')}{catalog.message}</p>
                  <button className="button outline" type="button" onClick={() => setCatalog({ kind: 'loading' })}>
                    {t(locale, 'app.retryCatalog')}
                  </button>
                </div>
              )}

              <div className="surface-card" hidden={createTab !== 'form'}>
                <CreateProjectForm templateItems={templateItems} onCreated={handleCreated} />
              </div>
              <div className="surface-card" hidden={createTab !== 'draft'}>
                <ProjectDraftPanel templateItems={templateItems} onCreated={handleCreated} />
              </div>
              <div className="surface-card" hidden={createTab !== 'import'}>
                <ProjectArchiveImport onImported={handleCreated} />
              </div>
            </section>

            {/* Selected Project Workspace (Tabbed Domains + Optional Right AI Copilot Split Pane) */}
            {selectedId !== null && systemSection === null && (
              <ProjectDetails
                key={selectedId}
                projectId={selectedId}
                launch={projectLaunch?.projectId === selectedId ? projectLaunch : undefined}
                taskLink={target?.taskId ? target : undefined}
                workflowRunLink={target?.workflowRunId ? target : undefined}
                reviewLink={target?.reviewId ? target : undefined}
                copilotOpen={copilotOpen}
                onToggleCopilot={toggleCopilot}
                requestedTab={requestedTab}
                onUpdated={list.refresh}
                onDeleted={() => {
                  list.refresh()
                  navigate(null)
                }}
              />
            )}
          </main>
        </div>

        <WorkbenchAssistant projectId={selectedId} language={locale} onQuickNavigate={handleQuickNavigate} />
      </div>
    </LocaleProvider>
  )
}
