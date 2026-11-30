/* Service Worker for Research Workbench background notifications */

self.addEventListener('install', () => {
  self.skipWaiting()
})

self.addEventListener('activate', (event) => {
  event.waitUntil(self.clients.claim())
})

function notificationUrl(value) {
  const base = new URL('/', self.location.origin)
  if (typeof value !== 'string' || !value.startsWith('/') || value.startsWith('//')) return base
  try {
    const target = new URL(value, base)
    if (target.origin === base.origin && !target.username && !target.password && !target.pathname.startsWith('//')) {
      return target
    }
  } catch {
    // Fall back to the workbench home when the payload does not contain a valid URL.
  }
  return base
}

self.addEventListener('push', (event) => {
  let payload = {}
  if (event.data) {
    try {
      const parsed = event.data.json()
      if (parsed && typeof parsed === 'object') payload = parsed
    } catch {
      payload = { body: event.data.text() }
    }
  }

  const title = typeof payload.title === 'string' && payload.title.trim()
    ? payload.title.trim()
    : '研究工作台'
  const body = typeof payload.body === 'string' && payload.body.trim()
    ? payload.body.trim()
    : '收到一条新的研究任务通知，点击查看详情。'
  const target = notificationUrl(payload.url)
  const url = target.pathname + target.search + target.hash
  const tag = typeof payload.tag === 'string' && payload.tag.trim()
    ? payload.tag.trim()
    : 'research-workbench-push'

  event.waitUntil(
    self.registration.showNotification(title, {
      body,
      tag,
      data: { url },
    }),
  )
})

self.addEventListener('notificationclick', (event) => {
  event.notification.close()
  const targetUrl = notificationUrl(event.notification.data?.url).href

  event.waitUntil((async () => {
    const windowClients = await self.clients.matchAll({ type: 'window', includeUncontrolled: true })
    for (const client of windowClients) {
      if (client.url === targetUrl && 'focus' in client) {
        return client.focus()
      }
    }
    if (windowClients.length > 0 && 'focus' in windowClients[0]) {
      const client = windowClients[0]
      if ('navigate' in client) {
        try {
          await client.navigate(targetUrl)
        } catch {
          // Keep focusing the active workbench window if navigation is unavailable.
        }
      }
      return client.focus()
    }
    if (self.clients.openWindow) {
      return self.clients.openWindow(targetUrl)
    }
  })())
})
