// Shows alerts from the controller. It keeps no copies of pages.
self.addEventListener('push', e => {
  let m = {}
  try { m = e.data.json() } catch { /* shown as a plain alert below */ }
  e.waitUntil(self.registration.showNotification(m.title || 'Den Controller', {
    body: m.body || 'Open the controller to see what happened.',
    tag: m.tag || 'alert', renotify: true, requireInteraction: m.level === 'bad',
    icon: '/icons/icon-192.png', badge: '/icons/badge-96.png',
  }))
})

self.addEventListener('notificationclick', e => {
  e.notification.close()
  e.waitUntil((async () => {
    const open = await self.clients.matchAll({ type: 'window', includeUncontrolled: true })
    for (const c of open) {
      try {
        // The page goes to its Health page itself, because a worker can't send
        // a page elsewhere that it doesn't control yet.
        c.postMessage('health')
        await c.focus()
        return
      } catch { /* try the next one */ }
    }
    await self.clients.openWindow('/#/health')
  })())
})

self.addEventListener('install', () => self.skipWaiting())
self.addEventListener('activate', e => e.waitUntil(self.clients.claim()))
