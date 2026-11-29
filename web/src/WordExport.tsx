import { useEffect, useId, useRef, useState } from 'react'
import { listMaterials } from './materials'
import type { Material } from './materials'
import { errorMessage, request } from './projects'

type WordPreset = 'default' | 'zh_paper' | 'thesis' | 'course_report'

const wordPresets: ReadonlyArray<readonly [WordPreset, string]> = [
  ['default', '默认版式（微软雅黑）'],
  ['zh_paper', '中文期刊论文（宋体/黑体 · 1.5 倍行距 · 三线表）'],
  ['thesis', '学位论文（装订边距 · 1.5 倍行距 · 三线表与页码）'],
  ['course_report', '课程报告（标准页边距 · 三线表与页码）'],
]

interface WordFile {
  filename: string
  sourceSha256: string
  sha256: string
  preset?: WordPreset
  templateSha256?: string
  downloadUrl?: string
}

interface WordStatus {
  configured: boolean
  file: WordFile | null
}

function isWordFile(value: unknown): value is WordFile {
  const file = value as Partial<WordFile> | null
  return !!file && typeof file.filename === 'string' && typeof file.sourceSha256 === 'string' && typeof file.sha256 === 'string'
    && (file.preset === undefined || typeof file.preset === 'string')
    && (file.templateSha256 === undefined || typeof file.templateSha256 === 'string')
    && (file.downloadUrl === undefined || typeof file.downloadUrl === 'string')
}

function isWordStatus(value: unknown): value is WordStatus {
  const status = value as Partial<WordStatus> | null
  return !!status && typeof status.configured === 'boolean' && (status.file === null || isWordFile(status.file))
}

function presetLabel(preset?: string) {
  const found = wordPresets.find(([value]) => value === preset)
  return found ? found[1] : '默认版式'
}

export function WordExport({ projectId, versionId, sourceSha256, dirty = false }: {
  projectId: string
  versionId: string
  sourceSha256: string
  dirty?: boolean
}) {
  const id = useId()
  const route = `/api/v1/projects/${encodeURIComponent(projectId)}/files/versions/${encodeURIComponent(versionId)}/word`
  const [status, setStatus] = useState<WordStatus>()
  const [templates, setTemplates] = useState<Material[]>([])
  const [preset, setPreset] = useState<WordPreset>('default')
  const [templateMaterialId, setTemplateMaterialId] = useState('')
  const [metaTitle, setMetaTitle] = useState('')
  const [metaAuthor, setMetaAuthor] = useState('')
  const [metaAbstract, setMetaAbstract] = useState('')
  const [error, setError] = useState('')
  const [busy, setBusy] = useState(false)
  const [revision, setRevision] = useState(0)
  const active = useRef<AbortController | null>(null)

  useEffect(() => {
    const controller = new AbortController()
    request(route, isWordStatus, { signal: controller.signal }).then((value) => {
      if (!controller.signal.aborted) setStatus(value)
    }).catch((err: unknown) => {
      if (!controller.signal.aborted) setError(errorMessage(err))
    })
    void listMaterials(projectId, controller.signal).then((page) => {
      if (controller.signal.aborted) return
      const docxTemplates = page.items.filter((item) => item.format === 'word' || /\.docx$/i.test(item.name))
      setTemplates(docxTemplates)
    }).catch(() => {
      // Optional template list failure does not block plain Word export.
    })
    return () => {
      controller.abort()
      active.current?.abort()
    }
  }, [projectId, route, revision])

  async function generate() {
    if (active.current) return
    const controller = new AbortController()
    active.current = controller
    setBusy(true)
    setError('')
    try {
      const payload: Record<string, string> = { preset }
      if (templateMaterialId) {
        payload.templateMaterialId = templateMaterialId
        if (metaTitle.trim()) payload.title = metaTitle.trim()
        if (metaAuthor.trim()) payload.author = metaAuthor.trim()
        if (metaAbstract.trim()) payload.abstract = metaAbstract.trim()
      }
      const file = await request(route, isWordFile, {
        method: 'POST',
        headers: { 'Content-Type': 'application/json' },
        body: JSON.stringify(payload),
        signal: controller.signal,
      })
      if (!controller.signal.aborted) setStatus({ configured: true, file })
    } catch (err) {
      if (!controller.signal.aborted) setError(errorMessage(err))
    } finally {
      if (!controller.signal.aborted) setBusy(false)
      active.current = null
    }
  }

  const file = status?.file?.sourceSha256 === sourceSha256 ? status.file : null
  const downloadHref = file?.downloadUrl || `${route}/download`

  return <div className="workspace-word-export">
    <div className="workspace-actions">
      <div className="field">
        <label htmlFor={`${id}-preset`}>Word 版式预设</label>
        <select id={`${id}-preset`} value={preset} disabled={busy}
          onChange={(event) => setPreset(event.currentTarget.value as WordPreset)}>
          {wordPresets.map(([value, label]) => <option key={value} value={value}>{label}</option>)}
        </select>
      </div>
      <div className="field">
        <label htmlFor={`${id}-template`}>学校/期刊 DOCX 模板（可选）</label>
        <select id={`${id}-template`} value={templateMaterialId} disabled={busy}
          onChange={(event) => setTemplateMaterialId(event.currentTarget.value)}>
          <option value="">不使用模板（内置版式）</option>
          {templates.map((item) => (
            <option key={item.materialId} value={item.materialId}>
              {item.name}（{item.sha256.slice(0, 8)}）
            </option>
          ))}
        </select>
      </div>
      {status?.configured && <button className="button outline" type="button" disabled={busy || dirty}
        onClick={() => void generate()}>
        {busy ? '正在生成 Word…' : file ? '按当前选项导出 Word' : '导出 Word'}
      </button>}
      {file && <a className="button outline" href={downloadHref} download>下载 Word</a>}
    </div>
    {templateMaterialId && (
      <div className="workspace-actions">
        <div className="field">
          <label htmlFor={`${id}-title`}>模板标题（{'{{title}}'}）</label>
          <input id={`${id}-title`} type="text" value={metaTitle} disabled={busy} placeholder="可选，替换模板中的 {{title}}"
            onChange={(event) => setMetaTitle(event.currentTarget.value)} />
        </div>
        <div className="field">
          <label htmlFor={`${id}-author`}>模板作者（{'{{author}}'}）</label>
          <input id={`${id}-author`} type="text" value={metaAuthor} disabled={busy} placeholder="可选，替换模板中的 {{author}}"
            onChange={(event) => setMetaAuthor(event.currentTarget.value)} />
        </div>
        <div className="field">
          <label htmlFor={`${id}-abstract`}>模板摘要（{'{{abstract}}'}）</label>
          <input id={`${id}-abstract`} type="text" value={metaAbstract} disabled={busy} placeholder="可选，替换模板中的 {{abstract}}"
            onChange={(event) => setMetaAbstract(event.currentTarget.value)} />
        </div>
      </div>
    )}
    {file && <p className="workspace-note">
      已生成 <code>{file.filename}</code> · 预设：{presetLabel(file.preset)}
      {file.templateSha256 ? <> · 模板 SHA-256 <code>{file.templateSha256.slice(0, 8)}</code></> : null}
    </p>}
    {status?.configured === false && !file && <p className="workspace-note">Word 导出组件未启用。</p>}
    {dirty && status?.configured && <p className="workspace-note">{file ? '可下载上次保存版本的 Word。' : '请保存稿件后导出。'}</p>}
    {error && <p className="form-error" role="alert">{error}</p>}
    {error && !status && <button className="button outline" type="button" onClick={() => {
      setError('')
      setRevision((current) => current + 1)
    }}>重试读取导出状态</button>}
  </div>
}
