import { ProjectApiError, request } from './projects'

export interface FileRecord {
  path: string
  versionId: string
  sha256: string
  size: number
  createdAt: string
}

export interface Document extends FileRecord {
  content: string
}

export interface FilePage {
  items: FileRecord[]
  nextCursor?: string
}

export interface EngineeringPreviewAsset extends FileRecord {
  relativePath: string
}

export interface EngineeringPreviewRecord {
  previewId: string
  file: FileRecord
  assets?: EngineeringPreviewAsset[]
}

interface EngineeringPreviewSnapshot {
  preview: EngineeringPreviewRecord | null
}

function isPathId(value: unknown): value is string {
  return typeof value === 'string' && value.length > 0 && value !== '.' && value !== '..'
}

export function isFileRecord(value: unknown): value is FileRecord {
  const record = value as Partial<FileRecord> | null
  return !!record && typeof record.path === 'string' && record.path.length > 0
    && isPathId(record.versionId)
    && typeof record.sha256 === 'string' && /^[a-f\d]{64}$/i.test(record.sha256)
    && typeof record.size === 'number' && Number.isSafeInteger(record.size) && record.size >= 0
    && typeof record.createdAt === 'string' && Number.isFinite(Date.parse(record.createdAt))
}

function isDocument(value: unknown): value is Document {
  return isFileRecord(value) && 'content' in value && typeof value.content === 'string'
}

function isFilePage(value: unknown): value is FilePage {
  const page = value as Partial<FilePage> | null
  return !!page && Array.isArray(page.items) && page.items.every(isFileRecord)
    && (page.nextCursor === undefined || typeof page.nextCursor === 'string')
}

function projectPath(projectId: string) {
  if (!isPathId(projectId)) throw new ProjectApiError('项目链接无效。', 400)
  return `/api/v1/projects/${encodeURIComponent(projectId)}`
}

function filesPath(projectId: string) {
  return `${projectPath(projectId)}/files`
}

function versionPath(projectId: string, versionId: string) {
  if (!isPathId(versionId)) throw new ProjectApiError('版本链接无效。', 400)
  return `${filesPath(projectId)}/versions/${encodeURIComponent(versionId)}`
}

export type WorkspaceFileKind = 'diagram' | 'markdown' | 'html' | 'csv'

export async function listFiles(projectId: string, signal: AbortSignal, cursor?: string, kind?: WorkspaceFileKind, search?: string) {
  const params = new URLSearchParams()
  if (kind) params.set('kind', kind)
  if (cursor) params.set('cursor', cursor)
  if (search) params.set('q', search)
  const query = params.size ? `?${params}` : ''
  return request(filesPath(projectId) + query, isFilePage, { signal })
}

function engineeringPreviewPath(projectId: string) {
  return `${projectPath(projectId)}/preview`
}

function engineeringPreviewInstancePath(projectId: string, previewId: string) {
  if (!isPathId(previewId)) throw new ProjectApiError('预览链接无效。', 400)
  return `${engineeringPreviewPath(projectId)}/${encodeURIComponent(previewId)}`
}

function isEngineeringPreviewAsset(value: unknown): value is EngineeringPreviewAsset {
  if (!isFileRecord(value)) return false
  const asset = value as Partial<EngineeringPreviewAsset>
  return typeof asset.relativePath === 'string' && asset.relativePath.length > 0
}

function isEngineeringPreviewSnapshot(value: unknown): value is EngineeringPreviewSnapshot {
  const preview = (value as Partial<EngineeringPreviewSnapshot> | null)?.preview
  return preview === null || (!!preview && isPathId(preview.previewId)
    && isFileRecord(preview.file) && /\.html?$/i.test(preview.file.path)
    && (preview.assets === undefined || (Array.isArray(preview.assets) && preview.assets.every(isEngineeringPreviewAsset))))
}

export async function getEngineeringPreview(projectId: string, signal: AbortSignal) {
  return request(engineeringPreviewPath(projectId), isEngineeringPreviewSnapshot, { signal, cache: 'no-store' })
}

export async function startEngineeringPreview(projectId: string, versionId: string, signal: AbortSignal) {
  if (!isPathId(versionId)) throw new ProjectApiError('请选择已保存的 HTML 文件版本。', 400)
  return request(engineeringPreviewPath(projectId), (value): value is { preview: EngineeringPreviewRecord } =>
    isEngineeringPreviewSnapshot(value) && value.preview?.file.versionId === versionId, {
    method: 'POST', headers: { 'Content-Type': 'application/json' }, body: JSON.stringify({ versionId }), signal,
  })
}

export async function stopEngineeringPreview(projectId: string, previewId: string, signal: AbortSignal) {
  return request(engineeringPreviewInstancePath(projectId, previewId), (value): value is { preview: null } =>
    isEngineeringPreviewSnapshot(value) && value.preview === null, { method: 'DELETE', signal })
}

export function engineeringPreviewDocumentPath(projectId: string, previewId: string) {
  return `${engineeringPreviewInstancePath(projectId, previewId)}/document`
}

export function diagramSvgPath(projectId: string, versionId: string) {
  return `${versionPath(projectId, versionId)}/diagram.svg`
}

export function diagramPdfPath(projectId: string, versionId: string) {
  return `${versionPath(projectId, versionId)}/diagram.pdf`
}

export function workspaceHTMLPath(projectId: string, versionId: string, action: 'preview' | 'download') {
  return `${versionPath(projectId, versionId)}/html/${action}`
}

export const workspaceBundleLimit = 24
export const workspaceBundleSizeLimitMiB = 32
export const workspaceBundleSizeLimit = workspaceBundleSizeLimitMiB * 1024 * 1024

export type WorkspaceBundleItem = { kind: 'version' | 'material' | 'artifact'; id: string }

export function workspaceBundleItemKey({ kind, id }: WorkspaceBundleItem) {
  return `${kind}:${id}`
}

export async function readWorkspaceBundle(projectId: string, items: readonly WorkspaceBundleItem[], signal: AbortSignal) {
  const path = `${filesPath(projectId)}/bundle`
  if (!items.length || items.length > workspaceBundleLimit
    || !items.every(({ kind, id }) => (kind === 'version' || kind === 'material' || kind === 'artifact') && isPathId(id))
    || new Set(items.map(workspaceBundleItemKey)).size !== items.length) {
    throw new ProjectApiError(`请选择 1 至 ${workspaceBundleLimit} 个不同的文件版本、资料原件或工作流原始成果。`, 400)
  }

  const zipType = 'application/zip'
  let response: Response
  try {
    response = await fetch(path, {
      method: 'POST', mode: 'same-origin', redirect: 'error', cache: 'no-store', signal,
      headers: { Accept: zipType, 'Content-Type': 'application/json' }, body: JSON.stringify({ items: items.map(({ kind, id }) => ({ kind, id })) }),
    })
  } catch (cause) {
    if (signal.aborted) throw cause
    throw new ProjectApiError('无法连接到项目服务，请检查连接后重试。', 0)
  }
  if (!response.ok) {
    const body = await response.json().catch(() => null) as { error?: { message?: unknown; code?: unknown } } | null
    const message = body?.error?.message
    const code = body?.error?.code
    throw new ProjectApiError(typeof message === 'string' && message.trim() ? message : `无法读取工作区 ZIP（HTTP ${response.status}）。`,
      response.status, typeof code === 'string' ? code : undefined)
  }
  const contentType = response.headers.get('Content-Type')?.split(';', 1)[0].trim().toLowerCase()
  if (contentType !== zipType) throw new ProjectApiError('项目服务返回的文件无法识别为 ZIP。', 422)
  return response.blob()
}

export async function readText(projectId: string, path: string, signal: AbortSignal) {
  return request(`${filesPath(projectId)}/text?${new URLSearchParams({ path })}`, isDocument, { signal })
}

export async function saveText(projectId: string, path: string, content: string, baseSha256: string, signal: AbortSignal) {
  return request(`${filesPath(projectId)}/text`, isDocument, {
    method: 'PUT', headers: { 'Content-Type': 'application/json' },
    body: JSON.stringify({ path, content, baseSha256 }), signal,
  })
}

export async function listVersions(projectId: string, path: string, signal: AbortSignal, cursor?: string) {
  const query = new URLSearchParams({ path })
  if (cursor) query.set('cursor', cursor)
  return request(`${filesPath(projectId)}/versions?${query}`, isFilePage, { signal })
}

export async function readVersion(projectId: string, versionId: string, signal: AbortSignal) {
  return request(versionPath(projectId, versionId), isDocument, { signal })
}

export async function restoreVersion(projectId: string, versionId: string, baseSha256: string, signal: AbortSignal) {
  return request(`${versionPath(projectId, versionId)}/restore`, isDocument, {
    method: 'POST', headers: { 'Content-Type': 'application/json' },
    body: JSON.stringify({ baseSha256 }), signal,
  })
}

export interface BatchRestorePreviewItem {
  path: string
  currentVersionId: string
  currentSha256: string
  targetVersionId: string
  targetSha256: string
  changed: boolean
  summary: string
}

export interface BatchRestoreResult {
  requestId?: string
  restoreId?: string
  targetTimestamp?: string
  rollbackOf?: string
  beforeSnapshots: FileRecord[]
  restoredFiles: FileRecord[]
  skippedFiles?: FileRecord[]
  createdAt?: string
  rolledBack?: boolean
}

function isBatchRestorePreviewItem(value: unknown): value is BatchRestorePreviewItem {
  const item = value as Partial<BatchRestorePreviewItem> | null
  return !!item && typeof item.path === 'string' && item.path.length > 0
    && isPathId(item.currentVersionId) && isPathId(item.targetVersionId)
    && typeof item.currentSha256 === 'string' && typeof item.targetSha256 === 'string'
    && typeof item.changed === 'boolean' && typeof item.summary === 'string'
}

function isBatchRestorePreviewResponse(value: unknown): value is { items: BatchRestorePreviewItem[] } {
  const res = value as { items?: unknown } | null
  return !!res && Array.isArray(res.items) && res.items.every(isBatchRestorePreviewItem)
}

function isBatchRestoreResult(value: unknown): value is BatchRestoreResult {
  const res = value as Partial<BatchRestoreResult> | null
  return !!res && Array.isArray(res.beforeSnapshots) && res.beforeSnapshots.every(isFileRecord)
    && Array.isArray(res.restoredFiles) && res.restoredFiles.every(isFileRecord)
}

function isBatchRestoreReceiptsResponse(value: unknown): value is { items: BatchRestoreResult[] } {
  const res = value as { items?: unknown } | null
  return !!res && Array.isArray(res.items) && res.items.every(isBatchRestoreResult)
}

export async function previewBatchRestore(
  projectId: string,
  items: ReadonlyArray<{ path: string; targetVersionId: string }>,
  signal: AbortSignal,
) {
  return request(`${projectPath(projectId)}/workspace/restore-preview`, isBatchRestorePreviewResponse, {
    method: 'POST',
    headers: { 'Content-Type': 'application/json' },
    body: JSON.stringify({ items }),
    signal,
  })
}

export interface BatchRestoreItem {
  path: string
  targetVersionId: string
  expectedCurrentSha256: string
  expectedCurrentVersionId?: string
}

function submitBatchRestore(
  projectId: string,
  payload: { items: readonly BatchRestoreItem[]; rollbackOf?: string } | { rollbackOf: string },
  signal: AbortSignal,
  requestId: string,
) {
  return request(`${projectPath(projectId)}/workspace/restore-batch`, isBatchRestoreResult, {
    method: 'POST',
    headers: { 'Content-Type': 'application/json', 'X-Request-Id': requestId },
    body: JSON.stringify({ requestId, ...payload }),
    signal,
  })
}

export async function executeBatchRestore(
  projectId: string,
  items: readonly BatchRestoreItem[],
  signal: AbortSignal,
  options?: { requestId?: string; rollbackOf?: string },
) {
  return submitBatchRestore(projectId, { items, rollbackOf: options?.rollbackOf || undefined }, signal,
    options?.requestId ?? crypto.randomUUID())
}

export async function rollbackBatchRestore(projectId: string, rollbackOf: string, signal: AbortSignal, requestId: string) {
  return submitBatchRestore(projectId, { rollbackOf }, signal, requestId)
}

export async function listBatchRestoreReceipts(projectId: string, signal: AbortSignal) {
  return request(`${projectPath(projectId)}/files/batch-restore/receipts`, isBatchRestoreReceiptsResponse, { signal })
}
