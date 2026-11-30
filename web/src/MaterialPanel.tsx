import { useEffect, useId, useRef, useState } from 'react'
import type { ChangeEvent } from 'react'
import { t, useLocale } from './i18n'
import { LocalDirectory } from './LocalDirectory'
import { MaterialImageGeneration } from './MaterialImageGeneration'
import { MaterialImagePreview } from './MaterialImagePreview'
import { MaterialImageReview } from './MaterialImageReview'
import {
  archiveFormatLabel, deleteMaterial, getMaterialPreview, getMaterialStructuredPreview, getMaterialTablePreview,
  isStructuredPreviewMaterialName, isTableMaterialName,
  listMaterials, materialDownloadPath, materialImagePreviewPath, renderDocxPages, uploadMaterial,
} from './materials'
import type { DocxPagesReceipt, Material, MaterialPreview, MaterialStructuredPreview, MaterialTablePreview } from './materials'
import { PdfPreview } from './PdfPreview'
import { WordPreview } from './WordPreviewQuote'
import { WorkspaceBundleAdd } from './WorkspaceBundle'
import type { BundleSelection } from './WorkspaceBundle'
import { errorMessage } from './projects'
import { turnReferenceLimit } from './turns'
import type { TurnReference } from './turns'
import './materials.css'

const materialDate = new Intl.DateTimeFormat('zh-CN', { dateStyle: 'medium', timeStyle: 'short' })
const sizeFormat = new Intl.NumberFormat('zh-CN', { maximumFractionDigits: 1 })
const readTimeout = 10_000

type ReadStatus = { kind: 'loading' } | { kind: 'error'; message: string }
type ListStatus = ReadStatus | { kind: 'ready' }
type PreviewStatus = ReadStatus | { kind: 'ready'; preview: MaterialPreview }
type TablePreviewStatus = ReadStatus | { kind: 'ready'; preview: MaterialTablePreview }
type StructuredPreviewStatus = ReadStatus | { kind: 'ready'; preview: MaterialStructuredPreview }
type DocxPagesStatus = ReadStatus | { kind: 'ready'; receipt: DocxPagesReceipt }
type UploadFailure = { name: string; message: string; file?: File }

function formatSize(size: number) {
  if (size >= 1_048_576) return `${sizeFormat.format(size / 1_048_576)} MiB`
  if (size >= 1_024) return `${sizeFormat.format(size / 1_024)} KiB`
  return `${size} B`
}

function mergeMaterials(current: Material[], incoming: Material[]) {
  const byId = new Map(current.map((material) => [material.materialId, material]))
  for (const material of incoming) byId.set(material.materialId, material)
  return [...byId.values()].sort((a, b) => Date.parse(b.createdAt) - Date.parse(a.createdAt))
}

function MaterialPreviewContent({ projectId, material, onWordQuote, quoteBlocked }: {
  projectId: string
  material: Material
  onWordQuote?: (text: string) => void
  quoteBlocked: boolean
}) {
  const [status, setStatus] = useState<PreviewStatus>({ kind: 'loading' })
  const [attempt, setAttempt] = useState(0)

  useEffect(() => {
    const controller = new AbortController()
    const signal = AbortSignal.any([controller.signal, AbortSignal.timeout(readTimeout)])
    void getMaterialPreview(projectId, material.materialId, signal).then((preview) => {
      if (!controller.signal.aborted) setStatus({ kind: 'ready', preview })
    }).catch((error: unknown) => {
      if (!controller.signal.aborted) setStatus({ kind: 'error', message: errorMessage(error) })
    })
    return () => controller.abort()
  }, [projectId, material.materialId, attempt])

  if (status.kind === 'loading') return <p className="material-note" role="status">正在加载预览…</p>
  if (status.kind === 'error') return (
    <div className="request-error">
      <p role="alert">{status.message}</p>
      <button className="button outline" type="button" onClick={() => {
        setStatus({ kind: 'loading' })
        setAttempt((value) => value + 1)
      }}>重试</button>
    </div>
  )
  const { text, truncated, sections } = status.preview
  const isWord = material.format === 'word'
  return (
    <>
      {isWord && (sections || text) ? <WordPreview text={text} sections={sections} name={material.name}
        onQuote={onWordQuote} quoteBlocked={quoteBlocked} />
        : text ? <pre className="material-text" tabIndex={0} aria-label={`文本预览：${material.name}`} dir="auto">{text}</pre>
          : <p className="material-note" role="status">{isWord ? '未读取到正文或表格文字。' : '文件无文本内容'}</p>}
      {truncated && <p className="material-note" role="status">
        {isWord ? '文字节选已截断，可下载 Word 原件。' : '预览已截断，可下载原件查看全文。'}
      </p>}
    </>
  )
}

function MaterialTablePreviewContent({ projectId, material }: { projectId: string; material: Material }) {
  const [status, setStatus] = useState<TablePreviewStatus>({ kind: 'loading' })
  const [attempt, setAttempt] = useState(0)

  useEffect(() => {
    const controller = new AbortController()
    const signal = AbortSignal.any([controller.signal, AbortSignal.timeout(readTimeout)])
    void getMaterialTablePreview(projectId, material.materialId, signal).then((preview) => {
      if (!controller.signal.aborted) setStatus({ kind: 'ready', preview })
    }).catch((error: unknown) => {
      if (!controller.signal.aborted) setStatus({ kind: 'error', message: errorMessage(error) })
    })
    return () => controller.abort()
  }, [projectId, material.materialId, attempt])

  if (status.kind === 'loading') return <p className="material-note" role="status">正在加载脱敏表格预览…</p>
  if (status.kind === 'error') return (
    <div className="request-error">
      <p role="alert">{status.message}</p>
      <button className="button outline" type="button" onClick={() => {
        setStatus({ kind: 'loading' })
        setAttempt((value) => value + 1)
      }}>重试</button>
    </div>
  )

  const { headers, rows, totalPreviewRows, truncated, maskedColumns, maskedCellCount } = status.preview
  return (
    <div className="material-table-preview" aria-label={`脱敏表格预览：${material.name}`}>
      <p className="material-note" role="status">
        已预览 {totalPreviewRows} 行{truncated ? '（仅显示前 50 行）' : ''} ·{' '}
        {maskedCellCount > 0 || maskedColumns.length > 0
          ? `已自动脱敏 ${maskedCellCount} 个敏感单元格${maskedColumns.length > 0 ? `（涉及列：${maskedColumns.join('、')}）` : ''}`
          : '未检测到需要脱敏的敏感个人信息'}
      </p>
      {headers.length === 0 ? (
        <p className="material-note">表格为空。</p>
      ) : (
        <div className="material-table-scroll" tabIndex={0}>
          <table className="material-table">
            <thead>
              <tr>
                {headers.map((header, idx) => (
                  <th key={idx} scope="col">{header || `第 ${idx + 1} 列`}</th>
                ))}
              </tr>
            </thead>
            <tbody>
              {rows.map((row, rIdx) => (
                <tr key={rIdx}>
                  {headers.map((_, cIdx) => (
                    <td key={cIdx}>{row[cIdx] ?? ''}</td>
                  ))}
                </tr>
              ))}
            </tbody>
          </table>
        </div>
      )}
    </div>
  )
}

function MaterialStructuredPreviewContent({ projectId, material }: { projectId: string; material: Material }) {
  const [status, setStatus] = useState<StructuredPreviewStatus>({ kind: 'loading' })
  const [attempt, setAttempt] = useState(0)

  useEffect(() => {
    const controller = new AbortController()
    const signal = AbortSignal.any([controller.signal, AbortSignal.timeout(readTimeout)])
    void getMaterialStructuredPreview(projectId, material.materialId, signal).then((preview) => {
      if (!controller.signal.aborted) setStatus({ kind: 'ready', preview })
    }).catch((error: unknown) => {
      if (!controller.signal.aborted) setStatus({ kind: 'error', message: errorMessage(error) })
    })
    return () => controller.abort()
  }, [projectId, material.materialId, attempt])

  if (status.kind === 'loading') return <p className="material-note" role="status">正在加载结构化预览…</p>
  if (status.kind === 'error') return (
    <div className="request-error">
      <p role="alert">{status.message}</p>
      <button className="button outline" type="button" onClick={() => {
        setStatus({ kind: 'loading' })
        setAttempt((value) => value + 1)
      }}>重试</button>
    </div>
  )

  const { preview } = status
  if (preview.kind === 'archive') {
    const entries = preview.entries ?? []
    const unsafeCount = preview.unsafeCount ?? 0
    return (
      <div className="material-table-preview" aria-label={`压缩包结构化预览：${material.name}`}>
        <p className="material-note" role="status">
          压缩包格式：{preview.format?.toUpperCase() ?? 'ARCHIVE'} · 共 {preview.totalEntries ?? entries.length} 项
          {preview.truncated ? '（仅显示前 100 项）' : ''} ·{' '}
          {unsafeCount > 0 ? `拦截 ${unsafeCount} 个异常/路径穿越条目` : '未发现路径穿越或异常条目'}
        </p>
        {entries.length === 0 ? (
          <p className="material-note">压缩包内没有条目。</p>
        ) : (
          <div className="material-table-scroll" tabIndex={0}>
            <table className="material-table">
              <thead>
                <tr>
                  <th scope="col">成员相对路径</th>
                  <th scope="col">未压缩大小</th>
                  <th scope="col">安全检查</th>
                </tr>
              </thead>
              <tbody>
                {entries.map((entry, idx) => (
                  <tr key={idx}>
                    <td><code dir="auto">{entry.path}</code></td>
                    <td>{entry.isDir ? '目录' : formatSize(entry.size)}</td>
                    <td className={entry.blocked ? 'form-error' : undefined}>
                      {entry.blocked ? (entry.warning ?? '已拦截异常条目') : '正常'}
                    </td>
                  </tr>
                ))}
              </tbody>
            </table>
          </div>
        )}
      </div>
    )
  }

  const lines = preview.lines ?? []
  return (
    <div className="material-table-preview" aria-label={`代码结构化预览：${material.name}`}>
      <p className="material-note" role="status">
        语言：{preview.language} · 共 {preview.totalLines ?? lines.length} 行
        {preview.truncated ? '（仅显示前 200 行或前 64 KiB）' : ''}
      </p>
      {lines.length === 0 ? (
        <p className="material-note">文件为空。</p>
      ) : (
        <div className="material-code-preview" tabIndex={0}>
          {lines.map((line) => (
            <div key={line.number} className="material-code-line">
              <span className="material-code-lineno">{line.number}</span>
              <code className="material-code-text" dir="auto">{line.text || ' '}</code>
            </div>
          ))}
        </div>
      )}
    </div>
  )
}

function DocxPagesPreviewContent({ projectId, material, quoteBlocked, onPdfQuote }: {
  projectId: string
  material: Material
  quoteBlocked: boolean
  onPdfQuote?: (page: number, text: string, renderedPdfSha256: string) => void
}) {
  const [status, setStatus] = useState<DocxPagesStatus>({ kind: 'loading' })
  const [attempt, setAttempt] = useState(0)

  useEffect(() => {
    const controller = new AbortController()
    const signal = AbortSignal.any([controller.signal, AbortSignal.timeout(65_000)])
    void renderDocxPages(projectId, material.materialId, signal).then((receipt) => {
      if (controller.signal.aborted) return
      if (receipt.materialId !== material.materialId || receipt.sourceSha256 !== material.sha256) {
        setStatus({ kind: 'error', message: '真分页回执与当前资料版本不一致，请重试。' })
        return
      }
      setStatus({ kind: 'ready', receipt })
    }).catch((error: unknown) => {
      if (!controller.signal.aborted) setStatus({ kind: 'error', message: errorMessage(error) })
    })
    return () => controller.abort()
  }, [projectId, material.materialId, material.sha256, attempt])

  if (status.kind === 'loading') return <p className="material-note" role="status">正在渲染 DOCX 真分页 PDF（最多等待 60 秒）…</p>
  if (status.kind === 'error') return (
    <div className="request-error">
      <p role="alert">{status.message}</p>
      <button className="button outline" type="button" onClick={() => {
        setStatus({ kind: 'loading' })
        setAttempt((value) => value + 1)
      }}>重试真分页渲染</button>
    </div>
  )

  const { receipt } = status
  return (
    <div className="material-docx-pages" aria-label={`DOCX 真分页预览：${material.name}`}>
      <p className="material-note" role="status">
        真实分页：共 {receipt.pageCount} 页 · 渲染器 <code>{receipt.renderer}</code> ·{' '}
        {receipt.cached ? '命中缓存' : '本次新渲染'} · PDF 大小 {formatSize(receipt.pdfSize)} ·{' '}
        PDF SHA-256 <code title={receipt.pdfSha256}>{receipt.pdfSha256.slice(0, 8)}</code>
      </p>
      <PdfPreview url={receipt.pdfUrl} quoteBlocked={quoteBlocked}
        onQuote={onPdfQuote && ((page, text) => onPdfQuote(page, text, receipt.pdfSha256))} />
    </div>
  )
}

interface MaterialPanelProps {
  projectId: string
  onReference?: (material: Material) => void
  onPdfQuote?: (material: Material, page: number, text: string, renderedPdfSha256?: string) => void
  onWordQuote?: (material: Material, text: string) => void
  references?: readonly TurnReference[]
  allowSoftwareFolder?: boolean
  bundleSelection: BundleSelection
}

function matchesMaterialQuery(name: string, q: string) {
  return q === '' || name.includes(q)
}

export function MaterialPanel({ projectId, onReference, onPdfQuote, onWordQuote, references = [],
  allowSoftwareFolder, bundleSelection }: MaterialPanelProps) {
  const locale = useLocale()
  const headingId = useId()
  const queryId = useId()
  const [items, setItems] = useState<Material[]>([])
  const [nextCursor, setNextCursor] = useState<string>()
  const [status, setStatus] = useState<ListStatus>({ kind: 'loading' })
  const [query, setQuery] = useState('')
  const [pageRequest, setPageRequest] = useState<{ q: string; cursor?: string }>({ q: '' })
  const [previewId, setPreviewId] = useState<string>()
  const [docxPagesId, setDocxPagesId] = useState<string>()
  const [tablePreviewId, setTablePreviewId] = useState<string>()
  const [structuredPreviewId, setStructuredPreviewId] = useState<string>()
  const [confirmRemoveId, setConfirmRemoveId] = useState<string>()
  const [removingId, setRemovingId] = useState<string>()
  const [removeError, setRemoveError] = useState<string>()
  const [imageReviewId, setImageReviewId] = useState<string>()
  const [generationOpen, setGenerationOpen] = useState(false)
  const [uploading, setUploading] = useState<'files' | 'folder'>()
  const [uploadedCount, setUploadedCount] = useState(0)
  const [failures, setFailures] = useState<UploadFailure[]>([])
  const fileInput = useRef<HTMLInputElement>(null)
  const folderInput = useRef<HTMLInputElement>(null)
  const queryInput = useRef<HTMLInputElement>(null)
  const uploadRequest = useRef<AbortController | null>(null)
  const appliedQuery = useRef(pageRequest.q)
  appliedQuery.current = pageRequest.q
  const referenceLimitReached = references.length >= turnReferenceLimit
  const referenceLimitHint = `${headingId}-reference-limit`

  useEffect(() => {
    const controller = new AbortController()
    const signal = AbortSignal.any([controller.signal, AbortSignal.timeout(readTimeout)])
    void listMaterials(projectId, signal, pageRequest.cursor, pageRequest.q).then((page) => {
      if (controller.signal.aborted) return
      setItems((current) => mergeMaterials(current, page.items))
      setNextCursor(page.nextCursor)
      setStatus({ kind: 'ready' })
    }).catch((error: unknown) => {
      if (!controller.signal.aborted) setStatus({ kind: 'error', message: errorMessage(error) })
    })
    return () => controller.abort()
  }, [projectId, pageRequest])

  useEffect(() => () => uploadRequest.current?.abort(), [projectId])

  function loadPage(cursor?: string) {
    if (status.kind === 'loading') return
    setStatus({ kind: 'loading' })
    setPageRequest({ q: pageRequest.q, cursor })
  }

  function applySearch(raw: string) {
    const q = raw.trim()
    setQuery(q)
    if (q === pageRequest.q && !pageRequest.cursor && status.kind !== 'error') return
    setItems([])
    setNextCursor(undefined)
    setStatus({ kind: 'loading' })
    setPageRequest({ q })
  }

  function clearSearch() {
    setQuery('')
    if (pageRequest.q || pageRequest.cursor) {
      setItems([])
      setNextCursor(undefined)
      setStatus({ kind: 'loading' })
      setPageRequest({ q: '' })
    }
    queryInput.current?.focus()
  }

  async function uploadFiles(event: ChangeEvent<HTMLInputElement>, kind: 'files' | 'folder') {
    const files = Array.from(event.currentTarget.files ?? [])
    event.currentTarget.value = ''
    if (!files.length || uploadRequest.current) return

    const controller = new AbortController()
    uploadRequest.current = controller
    setUploading(kind)
    setUploadedCount(0)
    setFailures([])
    try {
      const uploads = kind === 'folder'
        ? [await (await import('./softwareFolder')).packSoftwareFolder(files, controller.signal)]
        : files
      for (const file of uploads) {
        if (controller.signal.aborted) return
        try {
          const material = await uploadMaterial(projectId, file, controller.signal)
          if (controller.signal.aborted) return
          if (matchesMaterialQuery(material.name, appliedQuery.current)) {
            setItems((current) => mergeMaterials(current, [material]))
          }
          setUploadedCount((count) => count + 1)
        } catch (error) {
          if (controller.signal.aborted) return
          setFailures((current) => [...current, { name: file.name, message: errorMessage(error), file }])
        }
      }
    } catch (error) {
      if (!controller.signal.aborted) {
        setFailures([{ name: files[0].webkitRelativePath.split('/')[0], message: errorMessage(error) }])
      }
    } finally {
      uploadRequest.current = null
      if (!controller.signal.aborted) setUploading(undefined)
    }
  }

  async function retryFailedUploads() {
    const retryable = failures.filter((item): item is UploadFailure & { file: File } => !!item.file)
    if (!retryable.length || uploadRequest.current) return
    const controller = new AbortController()
    uploadRequest.current = controller
    setUploading('files')
    setUploadedCount(0)
    const remaining: UploadFailure[] = failures.filter((item) => !item.file)
    setFailures(remaining)
    try {
      for (const item of retryable) {
        if (controller.signal.aborted) return
        try {
          const material = await uploadMaterial(projectId, item.file, controller.signal)
          if (controller.signal.aborted) return
          if (matchesMaterialQuery(material.name, appliedQuery.current)) {
            setItems((current) => mergeMaterials(current, [material]))
          }
          setUploadedCount((count) => count + 1)
        } catch (error) {
          if (controller.signal.aborted) return
          setFailures((current) => [...current, { name: item.name, message: errorMessage(error), file: item.file }])
        }
      }
    } finally {
      uploadRequest.current = null
      if (!controller.signal.aborted) setUploading(undefined)
    }
  }

  async function confirmRemoveMaterial(material: Material) {
    if (removingId) return
    const controller = new AbortController()
    setRemovingId(material.materialId)
    setRemoveError(undefined)
    try {
      const signal = AbortSignal.any([controller.signal, AbortSignal.timeout(readTimeout)])
      await deleteMaterial(projectId, material.materialId, signal)
      setItems((current) => current.filter((item) => item.materialId !== material.materialId))
      if (previewId === material.materialId) setPreviewId(undefined)
      if (docxPagesId === material.materialId) setDocxPagesId(undefined)
      if (tablePreviewId === material.materialId) setTablePreviewId(undefined)
      if (structuredPreviewId === material.materialId) setStructuredPreviewId(undefined)
      if (imageReviewId === material.materialId) setImageReviewId(undefined)
      setConfirmRemoveId(undefined)
    } catch (error) {
      setRemoveError(errorMessage(error))
    } finally {
      setRemovingId(undefined)
    }
  }

  return (
    <section className="material-panel" aria-labelledby={headingId}>
      <div className="material-heading">
        <h4 id={headingId}>{t(locale, 'panel.materials')}</h4>
        <div className="material-actions">
          <input ref={fileInput} type="file" multiple hidden onChange={(event) => void uploadFiles(event, 'files')} />
          <button className="button primary" type="button" aria-disabled={!!uploading}
            onClick={() => { if (!uploadRequest.current) fileInput.current?.click() }}>
            {uploading === 'files' ? t(locale, 'panel.uploading') : t(locale, 'panel.uploadFiles')}
          </button>
          {allowSoftwareFolder && <>
            <input ref={folderInput} type="file" {...{ webkitdirectory: '' }} hidden
              onChange={(event) => void uploadFiles(event, 'folder')} />
            <button className="button outline" type="button" aria-disabled={!!uploading} aria-describedby={`${headingId}-folder`}
              onClick={() => { if (!uploadRequest.current) folderInput.current?.click() }}>
              {uploading === 'folder' ? '正在导入目录…' : '上传目录'}
            </button>
          </>}
        </div>
      </div>
      <LocalDirectory projectId={projectId} onImported={(material) => {
        if (matchesMaterialQuery(material.name, appliedQuery.current)) {
          setItems((current) => mergeMaterials(current, [material]))
        }
      }} />
      <details className="material-generation" onToggle={(event) => setGenerationOpen(event.currentTarget.open)}>
        <summary>生成科研图片</summary>
        {generationOpen && <MaterialImageGeneration projectId={projectId} onMaterial={(material) => {
          if (matchesMaterialQuery(material.name, appliedQuery.current)) {
            setItems((current) => mergeMaterials(current, [material]))
          }
        }} />}
      </details>
      <form className="field" role="search" aria-label="资料检索" onSubmit={(event) => {
        event.preventDefault()
        applySearch(query)
      }}>
        <label htmlFor={queryId}>按文件名搜索</label>
        <div className="material-search-controls">
          <input id={queryId} ref={queryInput} type="search" value={query} autoComplete="off"
            onChange={(event) => setQuery(event.currentTarget.value)} />
          <button className="button outline" type="submit">搜索</button>
          {(query || pageRequest.q) && <button className="button outline" type="button" onClick={clearSearch}>清除</button>}
        </div>
      </form>
      {allowSoftwareFolder && <p id={`${headingId}-folder`} className="material-note">
        目录内的源码和文字说明将保留相对路径，打包成一份可选的 ZIP 资料。
      </p>}
      {bundleSelection.items.length > 0 && <p className="material-note">
        <a href="#workspace-bundle">查看工作区 ZIP 清单（{bundleSelection.items.length} 项）</a>
      </p>}
      {onReference && referenceLimitReached && <p id={referenceLimitHint} className="material-note" role="status">
        已选满 {turnReferenceLimit} 份资料，移除一份后可继续选择。
      </p>}
      {uploadedCount > 0 && !uploading && <p className="material-note" role="status">上传成功 {uploadedCount} 个文件</p>}
      {failures.length > 0 && <div role="alert" className="material-failures-box">
        <ul className="material-failures form-error">
          {failures.map(({ name, message }, index) => <li key={index}><bdi>{name}</bdi> 上传失败：{message}</li>)}
        </ul>
        {failures.some((item) => !!item.file) && (
          <button className="button outline" type="button" disabled={!!uploading} onClick={() => void retryFailedUploads()}>
            重试失败项
          </button>
        )}
      </div>}
      {removeError && <p className="form-error" role="alert">{removeError}</p>}
      {items.length > 0 && <ul className="material-list" role="list">
        {items.map((material) => {
          const isOpen = previewId === material.materialId
          const previewRegion = `${headingId}-preview-${material.materialId}`
          const isDocxPagesOpen = docxPagesId === material.materialId
          const docxPagesRegion = `${headingId}-docx-pages-${material.materialId}`
          const isPdf = material.format === 'pdf'
          const isWord = material.format === 'word'
          const isArchive = material.format === 'archive'
          const isTable = isTableMaterialName(material.name)
          const isTableOpen = tablePreviewId === material.materialId
          const tableRegion = `${headingId}-table-${material.materialId}`
          const isStructured = isStructuredPreviewMaterialName(material.name)
          const isStructuredOpen = structuredPreviewId === material.materialId
          const structuredRegion = `${headingId}-structured-${material.materialId}`
          const isConfirmingRemove = confirmRemoveId === material.materialId
          const hasText = !isPdf && !isArchive && (material.kind === 'text' || isWord)
          const imageType = material.kind === 'file' && /\.(png|jpe?g)$/i.test(material.name)
            ? (/\.png$/i.test(material.name) ? 'PNG' : 'JPEG') : undefined
          const canViewImage = !!imageType && material.size > 0 && material.size <= 8 * 1024 * 1024
          const reviewOpen = imageReviewId === material.materialId
          const reviewRegion = `${headingId}-image-review-${material.materialId}`
          const typeLabel = imageType ?? (isArchive ? archiveFormatLabel(material.name)
            : isPdf ? 'PDF' : isWord ? 'Word' : material.kind === 'text' ? '文本' : '文件')
          const canPreview = isPdf || canViewImage || hasText
          const previewLabel = isOpen ? '收起预览' : isPdf ? '预览 PDF' : canViewImage ? '预览图片' : '预览'
          const downloadPath = materialDownloadPath(projectId, material.materialId)
          const wordScopeId = isWord ? `${previewRegion}-scope` : undefined
          const reference = references.find(({ materialId }) => materialId === material.materialId)
          const fullReference = !!reference && reference.wordQuote === undefined
          const atLimit = referenceLimitReached && !reference
          return (
            <li className="material-row" key={material.materialId} data-material-id={material.materialId}>
              <div className="material-info">
                <strong dir="auto">{material.name}</strong>
                <div className="material-meta material-note">
                  <span>{typeLabel}</span>
                  <span>{formatSize(material.size)}</span>
                  <time dateTime={material.createdAt}>{materialDate.format(new Date(material.createdAt))}</time>
                  {(canPreview || isArchive || imageType) && <span>原文件 SHA-256 <code title={material.sha256}>{material.sha256.slice(0, 8)}</code></span>}
                </div>
                {isWord && <p className="material-note" id={wordScopeId}>正文和表格文字节选（预览最多 64 KiB，UTF-8）</p>}
              </div>
              <div className="material-actions">
                {isTable && <button className="button outline" type="button"
                  aria-label={`${isTableOpen ? '收起表格预览' : '预览表格（已脱敏）'}：${material.name}`}
                  aria-expanded={isTableOpen} aria-controls={tableRegion}
                  onClick={() => setTablePreviewId(isTableOpen ? undefined : material.materialId)}>
                  {isTableOpen ? '收起表格预览' : '预览表格（已脱敏）'}
                </button>}
                {isStructured && <button className="button outline" type="button"
                  aria-label={`${isStructuredOpen ? '收起结构化预览' : '结构化预览'}：${material.name}`}
                  aria-expanded={isStructuredOpen} aria-controls={structuredRegion}
                  onClick={() => setStructuredPreviewId(isStructuredOpen ? undefined : material.materialId)}>
                  {isStructuredOpen ? '收起结构化预览' : '结构化预览'}
                </button>}
                {canPreview && <button className="button outline" type="button"
                  aria-label={`${previewLabel}：${material.name}`} aria-expanded={isOpen} aria-controls={previewRegion}
                  aria-describedby={wordScopeId} onClick={() => setPreviewId(isOpen ? undefined : material.materialId)}>{previewLabel}</button>}
                {isWord && <button className="button outline" type="button"
                  aria-label={`${isDocxPagesOpen ? '收起真分页预览' : '真分页预览'}：${material.name}`}
                  aria-expanded={isDocxPagesOpen} aria-controls={docxPagesRegion}
                  onClick={() => setDocxPagesId(isDocxPagesOpen ? undefined : material.materialId)}>
                  {isDocxPagesOpen ? '收起真分页预览' : '真分页预览'}
                </button>}
                <a className="button outline" href={downloadPath}
                  aria-label={`下载原件：${material.name}`} download>下载原件</a>
                <WorkspaceBundleAdd item={{ kind: 'material', id: material.materialId, name: material.name, size: material.size }}
                  source="material" selection={bundleSelection} />
                {canViewImage && <button className="button outline" type="button"
                  aria-label={`${reviewOpen ? '收起图片复查' : '图片复查'}：${material.name}`}
                  aria-expanded={reviewOpen} aria-controls={reviewRegion}
                  onClick={() => setImageReviewId(reviewOpen ? undefined : material.materialId)}>
                  {reviewOpen ? '收起图片复查' : '图片复查'}
                </button>}
                {hasText && onReference && <button className="button outline" type="button"
                  aria-label={`引用资料：${material.name}`} aria-pressed={fullReference} aria-disabled={atLimit}
                  aria-describedby={atLimit ? referenceLimitHint : undefined}
                  onClick={() => { if (!atLimit) onReference(material) }}>引用</button>}
                <button className="button outline" type="button"
                  aria-label={`移除资料：${material.name}`}
                  aria-expanded={isConfirmingRemove}
                  disabled={removingId === material.materialId}
                  onClick={() => {
                    setRemoveError(undefined)
                    setConfirmRemoveId(isConfirmingRemove ? undefined : material.materialId)
                  }}>
                  移除资料
                </button>
              </div>
              {isConfirmingRemove && (
                <div className="material-preview material-remove-confirm" role="group" aria-label={`确认移除：${material.name}`}>
                  <p className="material-note">
                    确认仅移除此资料版本（SHA-256 <code>{material.sha256.slice(0, 8)}</code>）？同名其他版本不受影响。
                  </p>
                  <div className="material-actions">
                    <button className="button outline" type="button" disabled={removingId === material.materialId}
                      onClick={() => void confirmRemoveMaterial(material)}>
                      {removingId === material.materialId ? '正在移除…' : '确认移除'}
                    </button>
                    <button className="button outline" type="button" disabled={removingId === material.materialId}
                      onClick={() => setConfirmRemoveId(undefined)}>
                      取消
                    </button>
                  </div>
                </div>
              )}
              {isTable && <div className="material-preview" id={tableRegion} hidden={!isTableOpen}>
                {isTableOpen && <MaterialTablePreviewContent projectId={projectId} material={material} />}
              </div>}
              {isStructured && <div className="material-preview" id={structuredRegion} hidden={!isStructuredOpen}>
                {isStructuredOpen && <MaterialStructuredPreviewContent projectId={projectId} material={material} />}
              </div>}
              {canViewImage && <div className="material-preview" id={reviewRegion} hidden={!reviewOpen}>
                {reviewOpen && <MaterialImageReview projectId={projectId} material={material} />}
              </div>}
              {isWord && <div className="material-preview" id={docxPagesRegion} hidden={!isDocxPagesOpen}>
                {isDocxPagesOpen && <DocxPagesPreviewContent projectId={projectId} material={material}
                  quoteBlocked={atLimit}
                  onPdfQuote={onPdfQuote && ((page, text, renderedPdfSha256) => onPdfQuote(material, page, text, renderedPdfSha256))} />}
              </div>}
              {canPreview && <div className="material-preview" id={previewRegion} hidden={!isOpen}>
                {isOpen && (isPdf ? (
                  <PdfPreview url={downloadPath} quoteBlocked={atLimit}
                    onQuote={onPdfQuote && ((page, text) => onPdfQuote(material, page, text))} />
                ) : canViewImage ? <MaterialImagePreview key={material.materialId} name={material.name}
                  url={materialImagePreviewPath(projectId, material.materialId)} />
                  : <MaterialPreviewContent material={material} projectId={projectId} quoteBlocked={atLimit}
                    onWordQuote={onWordQuote && ((text) => onWordQuote(material, text))} />)}
              </div>}
            </li>
          )
        })}
      </ul>}
      {status.kind === 'loading' && !nextCursor && <p className="material-note" role="status">正在加载资料…</p>}
      {status.kind === 'ready' && items.length === 0 && <p className="material-note" role="status">
        {pageRequest.q ? '没有匹配的资料' : '暂无资料'}
      </p>}
      {status.kind === 'error' && (
        <div className="request-error">
          <p role="alert">{status.message}</p>
          <button className="button outline" type="button" onClick={() => loadPage(pageRequest.cursor)}>重试</button>
        </div>
      )}
      {nextCursor && status.kind !== 'error' && <button className="button outline" type="button"
        aria-disabled={status.kind === 'loading'} onClick={() => loadPage(nextCursor)}>
        {status.kind === 'loading' ? '正在加载…' : '加载更多'}
      </button>}
    </section>
  )
}
