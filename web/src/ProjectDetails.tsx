import { useCallback, useEffect, useState } from 'react'
import type { MouseEvent } from 'react'
import {
  ChatIcon, CloseIcon, DiagramIcon, LabIcon, ManuscriptIcon, MaterialsIcon,
  OverviewIcon, SettingsIcon, SparkleIcon, WorkflowIcon,
} from './Icons'
import { t, useLocale } from './i18n'
import { Conversation } from './Conversation'
import type { CreateProjectLaunchOptions } from './CreateProjectForm'
import { DiagramPanel } from './DiagramPanel'
import { EngineeringPreview } from './EngineeringPreview'
import { LiteraturePanel } from './LiteraturePanel'
import { isPDFEvidenceReference } from './ManuscriptPDFEvidence'
import { MaterialPanel } from './MaterialPanel'
import type { ReviewLink } from './notificationApi'
import { ProjectAdministration } from './ProjectAdministration'
import { ProjectArtifacts } from './ProjectArtifacts'
import { ProjectEventsPanel } from './ProjectEventsPanel'
import { ProjectMemorySummary } from './ProjectMemorySummary'
import { ProjectTaskQueue } from './ProjectTaskQueue'
import { QuestionnairePanel } from './QuestionnairePanel'
import { RestrictedScriptPanel } from './RestrictedScriptPanel'
import { ReviewNoticeDetail } from './ReviewNoticeDetail'
import { SurveyPanel } from './SurveyPanel'
import { TaskPanel } from './TaskPanel'
import type { Task, TaskLink } from './tasks'
import { WorkflowPanel } from './WorkflowPanel'
import type { WorkflowRunLink } from './WorkflowRunHistory'
import { bundleAddState } from './WorkspaceBundle'
import type { BundleEntry, BundleSelection } from './WorkspaceBundle'
import { WorkspacePanel } from './WorkspacePanel'
import type { Material } from './materials'
import { errorMessage, getProject, ProjectApiError, templates } from './projects'
import type { Project } from './projects'
import {
  isManuscriptSelection, isManuscriptSelections, isTurnReferences, manuscriptSelectionLimit, sameManuscriptSelection, turnReferenceLimit,
} from './turns'
import type { ManuscriptSelection, ManuscriptSelectionInput, TurnReference } from './turns'
import { workspaceBundleItemKey } from './workspace'
import type { FileRecord } from './workspace'

export type ProjectDomainTab =
  | 'overview'
  | 'workflow'
  | 'manuscript'
  | 'materials'
  | 'compute'
  | 'diagrams'
  | 'conversation'
  | 'settings'

const dateFormat = new Intl.DateTimeFormat('zh-CN', { dateStyle: 'medium' })
const dateTimeFormat = new Intl.DateTimeFormat('zh-CN', { dateStyle: 'medium', timeStyle: 'short' })

export function ProjectDate({ value, withTime = false }: { value: string; withTime?: boolean }) {
  return <time dateTime={value}>{(withTime ? dateTimeFormat : dateFormat).format(new Date(value))}</time>
}

export function LoadingState({ message }: { message: string }) {
  return (
    <div className="loading-state" role="status">
      <p>{message}</p>
      <div className="loading-lines" aria-hidden="true"><span /><span /></div>
    </div>
  )
}

export function RequestError({ message, onRetry }: { message: string; onRetry: () => void }) {
  const locale = useLocale()
  return (
    <div className="request-error">
      <p role="alert">{message}</p>
      <button className="button outline" type="button" onClick={onRetry}>{t(locale, 'details.retry')}</button>
    </div>
  )
}

type DetailState = { kind: 'loading' } | { kind: 'ready'; project: Project } | { kind: 'error'; message: string }

function readReferences(key: string): TurnReference[] {
  try {
    const saved: unknown = JSON.parse(sessionStorage.getItem(key) ?? 'null')
    return isTurnReferences(saved) ? saved : []
  } catch {
    return []
  }
}

function readManuscriptSelections(key: string): ManuscriptSelection[] {
  try {
    const saved: unknown = JSON.parse(sessionStorage.getItem(key) ?? 'null')
    if (isManuscriptSelections(saved)) return saved
    return isManuscriptSelection(saved) ? [saved] : []
  } catch {
    return []
  }
}

const validDomainTabs = new Set<ProjectDomainTab>([
  'overview', 'workflow', 'manuscript', 'materials', 'compute', 'diagrams', 'conversation', 'settings',
])

function tabFromHash(hash: string): ProjectDomainTab | undefined {
  switch (hash.replace(/^#/, '')) {
    case 'project-workspace':
    case 'workspace-bundle':
      return 'manuscript'
    case 'project-workflow':
      return 'workflow'
    case 'project-diagrams':
      return 'diagrams'
    case 'conversation-title':
      return 'conversation'
    default:
      return undefined
  }
}

function tabFromLocation(): ProjectDomainTab | undefined {
  if (typeof window === 'undefined') return undefined
  const hashTab = tabFromHash(window.location.hash)
  if (hashTab) return hashTab
  const param = new URLSearchParams(window.location.search).get('tab')
  if (param && validDomainTabs.has(param as ProjectDomainTab)) return param as ProjectDomainTab
  return undefined
}

function focusFragmentTarget(hash: string) {
  const id = hash.replace(/^#/, '')
  if (!id) return
  window.requestAnimationFrame(() => {
    const target = document.getElementById(id)
    if (!target) return
    if (target instanceof HTMLDetailsElement) target.open = true
    target.scrollIntoView({ behavior: 'smooth', block: 'start' })
    if (target instanceof HTMLDetailsElement) {
      target.querySelector<HTMLElement>('summary')?.focus()
    } else if (target.tabIndex >= 0 || target.matches('a,button,input,select,textarea')) {
      target.focus()
    } else {
      target.querySelector<HTMLElement>('h2,h3,h4,summary,button,a,input')?.focus()
    }
  })
}

function initialDomainTab(
  launch?: CreateProjectLaunchOptions,
  taskLink?: TaskLink,
  workflowRunLink?: WorkflowRunLink,
  reviewLink?: ReviewLink,
): ProjectDomainTab {
  if (workflowRunLink || launch?.startMode === 'start_workflow') return 'workflow'
  if (taskLink) return 'compute'
  if (reviewLink) return 'overview'
  if (launch?.startMode === 'collaborate') return 'conversation'
  return tabFromLocation() ?? 'overview'
}

export function ProjectDetails({
  projectId, launch, taskLink, workflowRunLink, reviewLink,
  copilotOpen = false, onToggleCopilot, requestedTab,
  onUpdated, onDeleted,
}: {
  projectId: string
  launch?: CreateProjectLaunchOptions
  taskLink?: TaskLink
  workflowRunLink?: WorkflowRunLink
  reviewLink?: ReviewLink
  copilotOpen?: boolean
  onToggleCopilot?: () => void
  requestedTab?: { tab: ProjectDomainTab; seq: number }
  onUpdated: (project: Project) => void
  onDeleted?: (projectId: string) => void
}) {
  const locale = useLocale()
  const [detail, setDetail] = useState<DetailState>({ kind: 'loading' })
  const [retry, setRetry] = useState(0)
  const [activeTab, setActiveTab] = useState<ProjectDomainTab>(() =>
    initialDomainTab(launch, taskLink, workflowRunLink, reviewLink),
  )
  const referenceKey = `research.references.${projectId}`
  const manuscriptKey = `research.manuscript-selection.${projectId}`
  const [references, setReferences] = useState(() => readReferences(referenceKey))
  const [manuscriptSelections, setManuscriptSelections] = useState(() => readManuscriptSelections(manuscriptKey))
  const [publishedPaths, setPublishedPaths] = useState<string[]>([])
  const [bundleItems, setBundleItems] = useState<BundleEntry[]>([])
  const [workflowRefresh, setWorkflowRefresh] = useState(0)
  const [acceptanceDraft, setAcceptanceDraft] = useState<{ file: FileRecord; openId: number }>()
  const [taskUpdates, setTaskUpdates] = useState<Task[]>([])

  const selectTab = useCallback((nextTab: ProjectDomainTab, options?: { pushHistory?: boolean; hash?: string }) => {
    setActiveTab(nextTab)
    if (options?.pushHistory !== false && typeof window !== 'undefined') {
      const url = new URL(window.location.href)
      const currentTabParam = url.searchParams.get('tab')
      const nextHash = options?.hash ? (options.hash.startsWith('#') ? options.hash : `#${options.hash}`) : ''
      if (nextTab === 'overview') url.searchParams.delete('tab')
      else url.searchParams.set('tab', nextTab)
      url.hash = nextHash
      const changed = currentTabParam !== url.searchParams.get('tab') || window.location.hash !== url.hash
      if (changed) window.history.pushState(null, '', url.href)
    }
    if (options?.hash) focusFragmentTarget(options.hash)
  }, [])

  useEffect(() => {
    if (workflowRunLink) setActiveTab('workflow')
    else if (taskLink) setActiveTab('compute')
    else if (reviewLink) setActiveTab('overview')
  }, [workflowRunLink, taskLink, reviewLink])

  useEffect(() => {
    if (requestedTab) selectTab(requestedTab.tab, { pushHistory: true })
  }, [requestedTab, selectTab])

  useEffect(() => {
    function syncTabFromUrl() {
      const urlTab = tabFromLocation()
      if (urlTab) setActiveTab(urlTab)
      else setActiveTab('overview')
      if (window.location.hash) focusFragmentTarget(window.location.hash)
    }
    window.addEventListener('popstate', syncTabFromUrl)
    window.addEventListener('hashchange', syncTabFromUrl)
    return () => {
      window.removeEventListener('popstate', syncTabFromUrl)
      window.removeEventListener('hashchange', syncTabFromUrl)
    }
  }, [])

  const handleFragmentNavigation = useCallback((event: MouseEvent<HTMLDivElement>) => {
    if (event.defaultPrevented || event.button !== 0 || event.metaKey || event.ctrlKey || event.shiftKey || event.altKey) return
    const target = event.target
    if (!(target instanceof Element)) return
    const anchor = target.closest<HTMLAnchorElement>('a[href^="#"]')
    if (!anchor) return
    const hash = anchor.getAttribute('href') ?? ''
    const mappedTab = tabFromHash(hash)
    if (!mappedTab) return
    event.preventDefault()
    if (mappedTab === 'conversation' && copilotOpen) {
      focusFragmentTarget(hash)
      return
    }
    selectTab(mappedTab, { pushHistory: true, hash })
  }, [copilotOpen, selectTab])

  const refreshWorkflow = useCallback(() => setWorkflowRefresh((version) => version + 1), [])

  const onTaskChanged = useCallback((task: Task) => {
    setTaskUpdates((previous) => {
      const newer = previous.find((item) => item.taskId === task.taskId && item.revision >= task.revision)
      return newer ? previous : [...previous.filter((item) => item.taskId !== task.taskId), task]
    })
  }, [])

  const templateId = detail.kind === 'ready' ? detail.project.templateId : undefined
  const hasWorkflow = templateId !== undefined && templateId !== 'freeform'
    && templateId !== 'automatic_review' && templateId !== 'interactive_survey' && templateId !== 'engineering_project'

  function reviewAppliedFile(file: FileRecord) {
    setAcceptanceDraft((current) => ({ file, openId: (current?.openId ?? 0) + 1 }))
    refreshWorkflow()
    if (hasWorkflow) selectTab('workflow', { pushHistory: true, hash: '#project-workflow' })
  }

  function addWorkspacePath(path: string) {
    setPublishedPaths((paths) => paths.includes(path) ? paths : [path, ...paths])
  }

  const taskSync = { updates: taskUpdates, onTaskChanged, onReviewAppliedFile: hasWorkflow ? reviewAppliedFile : undefined }
  const bundleSelection: BundleSelection = {
    items: bundleItems,
    onAdd: (item) => setBundleItems((current) => bundleAddState(current, item) === 'available' ? [...current, item] : current),
    onRemove: (item) => {
      const key = workspaceBundleItemKey(item)
      setBundleItems((current) => current.filter((entry) => workspaceBundleItemKey(entry) !== key))
    },
  }

  useEffect(() => {
    if (references.length) sessionStorage.setItem(referenceKey, JSON.stringify(references))
    else sessionStorage.removeItem(referenceKey)
  }, [referenceKey, references])

  useEffect(() => {
    try {
      if (manuscriptSelections.length) {
        const saved = manuscriptSelections.length === 1 ? manuscriptSelections[0] : manuscriptSelections
        sessionStorage.setItem(manuscriptKey, JSON.stringify(saved))
      } else sessionStorage.removeItem(manuscriptKey)
    } catch {
      // The current selection remains available when session storage is restricted.
    }
  }, [manuscriptKey, manuscriptSelections])

  function addManuscriptSelection(selection: ManuscriptSelection) {
    setManuscriptSelections((current) => {
      if (current.some(({ path }) => path === selection.path)) {
        return current.map((item) => item.path === selection.path ? selection : item)
      }
      return current.length < manuscriptSelectionLimit ? [...current, selection] : current
    })
  }

  const clearManuscriptSelections = useCallback((sent: readonly ManuscriptSelectionInput[]) => {
    setManuscriptSelections((current) => current.filter((item) =>
      !sent.some((selection) => sameManuscriptSelection(item, selection))))
  }, [])

  const clearReferences = useCallback((matches: (reference: TurnReference) => boolean) => {
    setReferences((current) => current.filter((reference) => !matches(reference)))
  }, [])

  function addReferenceQuote(selection: TurnReference) {
    setReferences((current) => {
      if (current.some((reference) => reference.materialId === selection.materialId)) {
        return current.map((reference) => reference.materialId === selection.materialId ? selection : reference)
      }
      return current.length < turnReferenceLimit ? [...current, selection] : current
    })
  }

  function addPdfQuote({ materialId, name, sha256 }: Material, page: number, quote: string, renderedPdfSha256?: string) {
    addReferenceQuote({ materialId, name, sha256, page, quote, ...(renderedPdfSha256 ? { renderedPdfSha256 } : {}) })
  }

  function addWordQuote({ materialId, name, sha256 }: Material, wordQuote: string) {
    addReferenceQuote({ materialId, name, sha256, wordQuote })
  }

  function toggleReference({ materialId, name, sha256 }: Material) {
    const fullReference = { materialId, name, sha256 }
    setReferences((current) => {
      const existing = current.find((reference) => reference.materialId === materialId)
      if (existing?.wordQuote !== undefined) {
        return current.map((reference) => reference === existing ? fullReference : reference)
      }
      if (existing) return current.filter((reference) => reference !== existing)
      return current.length < turnReferenceLimit ? [...current, fullReference] : current
    })
  }

  useEffect(() => {
    const controller = new AbortController()
    getProject(projectId, controller.signal).then((project) => {
      if (!controller.signal.aborted) setDetail({ kind: 'ready', project })
    }).catch((error: unknown) => {
      if (controller.signal.aborted) return
      const message = error instanceof ProjectApiError && error.status === 404
        ? '找不到此项目，请检查链接或从项目列表打开。'
        : errorMessage(error)
      setDetail({ kind: 'error', message })
    })
    return () => controller.abort()
  }, [projectId, retry])

  if (detail.kind === 'loading') {
    return (
      <div className="project-tab-body">
        <LoadingState message={t(locale, 'details.loading')} />
      </div>
    )
  }
  if (detail.kind === 'error') {
    return (
      <div className="project-tab-body">
        <RequestError message={detail.message} onRetry={() => {
          setDetail({ kind: 'loading' })
          setRetry((value) => value + 1)
        }} />
      </div>
    )
  }

  const { project } = detail
  const hasLiterature = project.templateId === 'literature_review' || project.templateId === 'paper'
    || project.templateId === 'topic' || project.templateId === 'proposal'
    || project.templateId === 'course_paper' || project.templateId === 'course_report'
    || project.templateId === 'full_research' || project.templateId === 'chinese_paper'
    || project.templateId === 'humanities_paper' || project.templateId === 'thesis'
    || project.templateId === 'existing_materials'

  const effectiveTab: ProjectDomainTab = activeTab === 'workflow' && !hasWorkflow ? 'overview' : activeTab
  const showDockedCopilot = copilotOpen && effectiveTab !== 'conversation'

  const tabs: Array<{ id: ProjectDomainTab; label: string; icon: typeof OverviewIcon; badge?: number }> = [
    { id: 'overview', label: t(locale, 'tab.overview'), icon: OverviewIcon },
    ...(hasWorkflow ? [{ id: 'workflow' as const, label: t(locale, 'tab.workflow'), icon: WorkflowIcon }] : []),
    { id: 'manuscript', label: t(locale, 'tab.manuscript'), icon: ManuscriptIcon, badge: manuscriptSelections.length || undefined },
    { id: 'materials', label: t(locale, 'tab.materials'), icon: MaterialsIcon, badge: references.length || undefined },
    { id: 'compute', label: t(locale, 'tab.compute'), icon: LabIcon },
    { id: 'diagrams', label: t(locale, 'tab.diagrams'), icon: DiagramIcon, badge: bundleItems.length || undefined },
    { id: 'conversation', label: t(locale, 'tab.conversation'), icon: ChatIcon },
    { id: 'settings', label: t(locale, 'tab.settings'), icon: SettingsIcon },
  ]

  const conversationElement = (
    <Conversation
      projectId={project.projectId}
      defaultTurnMode={project.defaultTurnMode}
      autoFocus={launch?.startMode === 'collaborate'}
      references={references}
      onClearReferences={clearReferences}
      manuscriptSelections={manuscriptSelections}
      onClearManuscriptSelections={clearManuscriptSelections}
      onWorkflowConfirmed={refreshWorkflow}
      taskSync={taskSync}
    />
  )

  return (
    <div className="workspace-split" data-copilot-open={showDockedCopilot} onClick={handleFragmentNavigation}>
      <div className="workspace-primary-col">
        {/* Project Context Banner & Horizontal Domain Tab Rail */}
        <header className="project-banner">
          <div className="project-banner-top">
            <div className="project-banner-heading">
              <h2 dir="auto">{project.displayName || project.title}</h2>
              <span className="badge badge-primary">{templates[project.templateId]}</span>
              {project.status === 'ARCHIVED'
                ? <span className="badge badge-warning">{t(locale, 'details.status.archived')}</span>
                : <span className="badge badge-success">{t(locale, 'details.status.ready')}</span>}
            </div>
            <div className="project-banner-meta">
              <span>{t(locale, 'details.revision')} #{project.revision}</span>
              <span aria-hidden="true">·</span>
              <ProjectDate value={project.createdAt} withTime />
            </div>
          </div>

          <div className="domain-tabbar" role="tablist" aria-label={t(locale, 'app.projectDetails')}>
            {tabs.map((tab) => {
              const IconComp = tab.icon
              return (
                <button
                  key={tab.id}
                  type="button"
                  role="tab"
                  className="domain-tab"
                  aria-selected={effectiveTab === tab.id}
                  onClick={() => selectTab(tab.id, { pushHistory: true })}
                >
                  <IconComp size={15} />
                  <span>{tab.label}</span>
                  {tab.badge ? <span className="badge badge-primary">{tab.badge}</span> : null}
                </button>
              )
            })}
          </div>
        </header>

        {/* Tabbed Domain Content (hidden preserves all in-memory drafts & state) */}
        <div className="project-tab-body">
          {/* 1. Overview & Memory */}
          <div className="project-tab-panel" role="tabpanel" hidden={effectiveTab !== 'overview'}>
            <dl className="project-properties">
              {project.displayName && project.displayName !== project.title && (
                <div><dt>{t(locale, 'details.researchTitle')}</dt><dd dir="auto">{project.title}</dd></div>
              )}
              <div><dt>{t(locale, 'details.template')}</dt><dd>{templates[project.templateId]}</dd></div>
              {project.goal && <div><dt>{t(locale, 'details.goal')}</dt><dd className="turn-content" dir="auto">{project.goal}</dd></div>}
              {project.deliverables && <div><dt>{t(locale, 'details.deliverables')}</dt><dd className="turn-content" dir="auto">{project.deliverables}</dd></div>}
              <div>
                <dt>{t(locale, 'details.status')}</dt>
                <dd>{project.status === 'ARCHIVED' ? t(locale, 'details.status.archived') : <span className="ready-label">{t(locale, 'details.status.ready')}</span>}</dd>
              </div>
              <div><dt>{t(locale, 'details.createdAt')}</dt><dd><ProjectDate value={project.createdAt} withTime /></dd></div>
              <div><dt>{t(locale, 'details.revision')}</dt><dd>{project.revision}</dd></div>
            </dl>
            {reviewLink && <ReviewNoticeDetail projectId={project.projectId} reviewLink={reviewLink} />}
            <ProjectMemorySummary projectId={project.projectId} />
            <ProjectTaskQueue projectId={project.projectId} onStopped={refreshWorkflow} />
            <ProjectEventsPanel projectId={project.projectId} />
          </div>

          {/* 2. Automated Workflow */}
          {hasWorkflow && (
            <div className="project-tab-panel" role="tabpanel" hidden={effectiveTab !== 'workflow'}>
              <WorkflowPanel
                projectId={project.projectId}
                templateId={templateId}
                refreshVersion={workflowRefresh}
                autoStart={launch?.startMode === 'start_workflow'}
                initialContestId={launch?.contestId}
                workflowRunLink={workflowRunLink}
                acceptanceDraft={acceptanceDraft}
                onClearAcceptanceDraft={(openId) => setAcceptanceDraft((current) =>
                  current?.openId === openId ? undefined : current)}
                onManuscriptSaved={addWorkspacePath}
                bundleSelection={bundleSelection}
              />
            </div>
          )}

          {/* 3. Manuscripts & Typesetting */}
          <div className="project-tab-panel" role="tabpanel" hidden={effectiveTab !== 'manuscript'}>
            <WorkspacePanel
              projectId={project.projectId}
              publishedPaths={publishedPaths}
              manuscriptIntake={project.templateId === 'automatic_review'}
              manuscriptSelections={manuscriptSelections}
              onManuscriptSelection={addManuscriptSelection}
              pdfReferences={references.filter(isPDFEvidenceReference)}
              bundleSelection={bundleSelection}
            />
          </div>

          {/* 4. Materials & Literature */}
          <div className="project-tab-panel" role="tabpanel" hidden={effectiveTab !== 'materials'}>
            <MaterialPanel
              key={project.projectId}
              projectId={project.projectId}
              onReference={toggleReference}
              onPdfQuote={addPdfQuote}
              onWordQuote={addWordQuote}
              references={references}
              allowSoftwareFolder={project.templateId === 'software_registration'}
              bundleSelection={bundleSelection}
            />
            {hasLiterature && <LiteraturePanel projectId={project.projectId} />}
          </div>

          {/* 5. Lab, Compute & Survey */}
          <div className="project-tab-panel" role="tabpanel" hidden={effectiveTab !== 'compute'}>
            <TaskPanel projectId={project.projectId} taskLink={taskLink} sync={taskSync} onReportSaved={addWorkspacePath} />
            <RestrictedScriptPanel projectId={project.projectId} onArtifactPublished={addWorkspacePath} />
            {project.templateId === 'interactive_survey' && (
              <QuestionnairePanel projectId={project.projectId} archived={project.status === 'ARCHIVED'} />
            )}
            <SurveyPanel projectId={project.projectId} />
          </div>

          {/* 6. Diagrams & Output Artifacts */}
          <div className="project-tab-panel" role="tabpanel" hidden={effectiveTab !== 'diagrams'}>
            <DiagramPanel projectId={project.projectId} />
            <ProjectArtifacts projectId={project.projectId} bundleSelection={bundleSelection} />
            {project.templateId === 'engineering_project' && (
              <EngineeringPreview
                key={`${project.projectId}:${project.status}`}
                projectId={project.projectId}
                archived={project.status === 'ARCHIVED'}
              />
            )}
          </div>

          {/* 7. Full-Width Conversation Tab (mounted when not docked in right copilot pane) */}
          <div className="project-tab-panel" role="tabpanel" hidden={effectiveTab !== 'conversation'}>
            {!showDockedCopilot && conversationElement}
          </div>

          {/* 8. Project Administration & Settings */}
          <div className="project-tab-panel" role="tabpanel" hidden={effectiveTab !== 'settings'}>
            <ProjectAdministration
              project={project}
              onUpdated={(updated) => {
                setDetail({ kind: 'ready', project: updated })
                onUpdated(updated)
              }}
              onDeleted={onDeleted}
            />
          </div>
        </div>
      </div>

      {/* Optional Right-Hand Docked AI Copilot Split Pane */}
      {showDockedCopilot && (
        <aside className="copilot-pane" aria-label={t(locale, 'shell.copilotTitle')}>
          <header className="copilot-pane-header">
            <span className="copilot-pane-title">
              <SparkleIcon size={15} />
              <span>{t(locale, 'shell.copilotTitle')}</span>
            </span>
            {onToggleCopilot && (
              <button
                type="button"
                className="icon-btn"
                aria-label={t(locale, 'shell.copilotClose')}
                title={t(locale, 'shell.copilotClose')}
                onClick={onToggleCopilot}
              >
                <CloseIcon size={15} />
              </button>
            )}
          </header>
          <div className="copilot-pane-body">
            {conversationElement}
          </div>
        </aside>
      )}
    </div>
  )
}
