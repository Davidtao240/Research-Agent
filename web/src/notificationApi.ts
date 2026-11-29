import { request } from './projects'

export type ReviewKind = 'simulation' | 'automatic'
export type ReviewLink = { reviewId: string; reviewVersionId: string; reviewKind: ReviewKind }

export interface TaskNotification {
  notificationId: string
  projectId: string
  projectName: string
  taskId: string
  workflowRunId?: string
  reviewVersionId?: string
  reviewKind?: ReviewKind
  instruction: string
  status: 'PROPOSED' | 'FAILED' | 'INTERRUPTED' | 'SUCCEEDED'
  createdAt: string
  read: boolean
}

export interface NotificationPage {
  items: TaskNotification[]
  unreadCount: number
  nextCursor?: string
}

const endpoint = '/api/v1/notifications'

function isId(value: unknown): value is string {
  return typeof value === 'string' && value.length > 0 && value !== '.' && value !== '..'
}

function isReviewKind(value: unknown): value is ReviewKind {
  return value === 'simulation' || value === 'automatic'
}

export function readReviewLink(reviewId: unknown, reviewVersionId: unknown, reviewKind: unknown): ReviewLink | undefined {
  if (isId(reviewId) && isId(reviewVersionId) && isReviewKind(reviewKind)) {
    return { reviewId, reviewVersionId, reviewKind }
  }
}

function isNotification(value: unknown): value is TaskNotification {
  const item = value as Partial<TaskNotification> | null
  return !!item && isId(item.notificationId) && isId(item.projectId)
    && (item.workflowRunId === undefined ? isId(item.taskId) : isId(item.workflowRunId) && typeof item.taskId === 'string')
    && (item.reviewVersionId === undefined || isId(item.reviewVersionId))
    && (item.reviewKind === undefined || isReviewKind(item.reviewKind))
    && typeof item.projectName === 'string' && typeof item.instruction === 'string'
    && (item.status === 'PROPOSED' || item.status === 'FAILED' || item.status === 'INTERRUPTED' || item.status === 'SUCCEEDED')
    && typeof item.createdAt === 'string' && Number.isFinite(Date.parse(item.createdAt)) && typeof item.read === 'boolean'
}

function isNotificationPage(value: unknown): value is NotificationPage {
  const page = value as Partial<NotificationPage> | null
  return !!page && Array.isArray(page.items) && page.items.every(isNotification)
    && typeof page.unreadCount === 'number' && Number.isSafeInteger(page.unreadCount) && page.unreadCount >= 0
    && (page.nextCursor === undefined || typeof page.nextCursor === 'string')
}

export function listNotifications(signal: AbortSignal, cursor?: string) {
  const query = cursor ? `?${new URLSearchParams({ cursor })}` : ''
  return request(endpoint + query, isNotificationPage, { cache: 'no-store', signal })
}

export function markNotificationRead(notificationId: string, signal: AbortSignal) {
  return request(`${endpoint}/${encodeURIComponent(notificationId)}`, (value): value is null => value === null, {
    method: 'PATCH', headers: { 'Content-Type': 'application/json' }, body: JSON.stringify({ read: true }), signal,
  })
}

export interface PushConfig {
  supported: boolean
  vapidConfigured: boolean
  publicKey?: string
  subscriptionCount: number
}

export interface PushSubscriptionReceipt {
  subscriptionId: string
  endpoint: string
  createdAt: string
}

export interface PushDeleteReceipt {
  removed: boolean
  subscriptionCount: number
}

const pushConfigEndpoint = '/api/v1/push/config'
const pushSubscriptionsEndpoint = '/api/v1/push/subscriptions'

function isPushConfig(value: unknown): value is PushConfig {
  const cfg = value as Partial<PushConfig> | null
  return !!cfg && typeof cfg.supported === 'boolean' && typeof cfg.vapidConfigured === 'boolean'
    && (cfg.publicKey === undefined || typeof cfg.publicKey === 'string')
    && typeof cfg.subscriptionCount === 'number' && Number.isSafeInteger(cfg.subscriptionCount) && cfg.subscriptionCount >= 0
}

function isPushSubscriptionReceipt(value: unknown): value is PushSubscriptionReceipt {
  const rec = value as Partial<PushSubscriptionReceipt> | null
  return !!rec && isId(rec.subscriptionId) && typeof rec.endpoint === 'string' && rec.endpoint.length > 0
    && typeof rec.createdAt === 'string'
}

function isPushDeleteReceipt(value: unknown): value is PushDeleteReceipt {
  const rec = value as Partial<PushDeleteReceipt> | null
  return !!rec && typeof rec.removed === 'boolean'
    && typeof rec.subscriptionCount === 'number' && Number.isSafeInteger(rec.subscriptionCount) && rec.subscriptionCount >= 0
}

export function getPushConfig(signal: AbortSignal) {
  return request(pushConfigEndpoint, isPushConfig, { cache: 'no-store', signal })
}

export function registerPushSubscription(
  input: { endpoint: string; p256dh: string; auth: string },
  signal?: AbortSignal,
) {
  return request(pushSubscriptionsEndpoint, isPushSubscriptionReceipt, {
    method: 'POST',
    headers: { 'Content-Type': 'application/json' },
    body: JSON.stringify(input),
    signal,
  })
}

export function unregisterPushSubscription(endpoint: string, signal?: AbortSignal) {
  return request(pushSubscriptionsEndpoint, isPushDeleteReceipt, {
    method: 'DELETE',
    headers: { 'Content-Type': 'application/json' },
    body: JSON.stringify({ endpoint }),
    signal,
  })
}
